package fcm

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"heckel.io/ntfy/v2/fcm/fcmtest"
)

func TestTokenSource_Token(t *testing.T) {
	server := fcmtest.NewServer(t)
	source, err := newTokenSource(server.KeyFile, http.DefaultClient)
	require.Nil(t, err)
	require.Equal(t, fcmtest.ProjectID, source.projectID)

	// The fake only issues a token for an assertion that is signed with the key and has the right claims
	token, err := source.Token(context.Background())
	require.Nil(t, err)
	require.Equal(t, "token-1", token)
}

func TestTokenSource_CachesToken(t *testing.T) {
	server := fcmtest.NewServer(t)
	source, err := newTokenSource(server.KeyFile, http.DefaultClient)
	require.Nil(t, err)
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			token, err := source.Token(context.Background())
			require.Nil(t, err)
			require.Equal(t, "token-1", token)
		}()
	}
	wg.Wait()
	require.Equal(t, 1, server.TokenRequests())
}

func TestTokenSource_RefreshesBeforeExpiry(t *testing.T) {
	server := fcmtest.NewServer(t)
	source, err := newTokenSource(server.KeyFile, http.DefaultClient)
	require.Nil(t, err)
	token, err := source.Token(context.Background())
	require.Nil(t, err)
	require.Equal(t, "token-1", token)
	require.WithinDuration(t, time.Now().Add(time.Hour), source.expires, time.Minute)
	require.Equal(t, source.expires.Round(0), source.expires) // Wall clock only: time passes while a host is suspended

	// Not yet close to its expiry
	setTokenExpiry(source, time.Now().Add(tokenRefreshBefore+time.Minute))
	token, err = source.Token(context.Background())
	require.Nil(t, err)
	require.Equal(t, "token-1", token)
	require.Equal(t, 1, server.TokenRequests())

	// Still valid, but close to its expiry: it is used while a new one is fetched in the background
	setTokenExpiry(source, time.Now().Add(tokenRefreshBefore-time.Minute))
	token, err = source.Token(context.Background())
	require.Nil(t, err)
	require.Equal(t, "token-1", token)
	require.Eventually(t, func() bool {
		token, err := source.Token(context.Background())
		return err == nil && token == "token-2"
	}, 5*time.Second, 5*time.Millisecond)
	require.Equal(t, 2, server.TokenRequests())
}

func TestTokenSource_RefreshDoesNotHoldUpSends(t *testing.T) {
	server := fcmtest.NewServer(t)
	source, err := newTokenSource(server.KeyFile, http.DefaultClient)
	require.Nil(t, err)
	token, err := source.Token(context.Background())
	require.Nil(t, err)
	require.Equal(t, "token-1", token)

	// Close to its expiry, and the token endpoint stalls: nobody waits for it
	release := server.BlockTokens()
	setTokenExpiry(source, time.Now().Add(time.Minute))
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 10; i++ {
			token, err := source.Token(context.Background())
			require.Nil(t, err)
			require.Equal(t, "token-1", token)
		}
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Error("a caller waits for the refresh")
	}
	release()
	require.Eventually(t, func() bool {
		token, err := source.Token(context.Background())
		return err == nil && token == "token-2"
	}, 5*time.Second, 5*time.Millisecond)
	require.Equal(t, 2, server.TokenRequests())
}

func TestTokenSource_KeepsValidTokenIfRefreshFails(t *testing.T) {
	server := fcmtest.NewServer(t)
	source, err := newTokenSource(server.KeyFile, http.DefaultClient)
	require.Nil(t, err)
	token, err := source.Token(context.Background())
	require.Nil(t, err)
	require.Equal(t, "token-1", token)

	// Close to its expiry, and the token endpoint is down: the token still works, so it is used, and
	// the endpoint is left alone for a moment
	server.FailTokens(http.StatusInternalServerError)
	setTokenExpiry(source, time.Now().Add(time.Minute))
	token, err = source.Token(context.Background())
	require.Nil(t, err)
	require.Equal(t, "token-1", token)
	require.Eventually(t, func() bool {
		source.mu.Lock()
		defer source.mu.Unlock()
		return source.err != nil
	}, 5*time.Second, 5*time.Millisecond)
	for i := 0; i < 10; i++ {
		token, err = source.Token(context.Background())
		require.Nil(t, err)
		require.Equal(t, "token-1", token)
	}
	require.Equal(t, 2, server.TokenRequests())

	// Expired: there is no token to fall back to, and the endpoint is still left alone
	setTokenExpiry(source, time.Now().Add(-time.Second))
	_, err = source.Token(context.Background())
	require.ErrorContains(t, err, "500")
	require.ErrorContains(t, err, "Token endpoint is down")
	require.Equal(t, 2, server.TokenRequests())

	// The token endpoint is back
	server.FailTokens(0)
	endTokenPause(source)
	token, err = source.Token(context.Background())
	require.Nil(t, err)
	require.Equal(t, "token-2", token)
}

func TestTokenSource_RemembersFailedFetch(t *testing.T) {
	// Without a token, a failure is not repeated by everybody who waits for one
	server := fcmtest.NewServer(t)
	source, err := newTokenSource(server.KeyFile, http.DefaultClient)
	require.Nil(t, err)
	server.FailTokens(http.StatusBadRequest)
	for i := 0; i < 10; i++ {
		_, err = source.Token(context.Background())
		require.ErrorContains(t, err, "Token endpoint is down")
	}
	require.Equal(t, 1, server.TokenRequests())

	server.FailTokens(0)
	endTokenPause(source)
	token, err := source.Token(context.Background())
	require.Nil(t, err)
	require.Equal(t, "token-1", token)
}

func TestTokenSource_WaitingForTokenRespectsContext(t *testing.T) {
	server := fcmtest.NewServer(t)
	source, err := newTokenSource(server.KeyFile, http.DefaultClient)
	require.Nil(t, err)

	// No token yet, and the token endpoint stalls: a second caller waits for the first, but only as long as it wants to
	release := server.BlockTokens()
	first := make(chan string)
	go func() {
		token, _ := source.Token(context.Background())
		first <- token
	}()
	require.Eventually(t, func() bool {
		return server.TokenRequests() == 1
	}, 5*time.Second, 5*time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	second := make(chan error)
	go func() {
		_, err := source.Token(ctx)
		second <- err
	}()
	select {
	case err := <-second:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(2 * time.Second):
		t.Error("second caller is still waiting")
	}
	release()
	require.Equal(t, "token-1", <-first)
	require.Equal(t, 1, server.TokenRequests())
}

func TestTokenSource_RejectedAssertion(t *testing.T) {
	// The key file names another token endpoint than the one asked, so the assertion's audience is wrong
	server := fcmtest.NewServer(t)
	source, err := newTokenSource(server.KeyFile, http.DefaultClient)
	require.Nil(t, err)
	source.tokenURL += "?other=1"
	_, err = source.Token(context.Background())
	require.NotNil(t, err)
	require.Contains(t, err.Error(), "invalid_grant")
}

func TestTokenSource_ContextCanceled(t *testing.T) {
	server := fcmtest.NewServer(t)
	source, err := newTokenSource(server.KeyFile, http.DefaultClient)
	require.Nil(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = source.Token(ctx)
	require.ErrorIs(t, err, context.Canceled)
}

func TestNewTokenSource_KeyFile(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.Nil(t, err)
	pkcs8, err := x509.MarshalPKCS8PrivateKey(key)
	require.Nil(t, err)
	pkcs8PEM := string(pem.EncodeToMemory(&pem.Block{
		Type:  "PRIVATE KEY",
		Bytes: pkcs8,
	}))
	pkcs1PEM := string(pem.EncodeToMemory(&pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(key),
	}))
	valid := func(change func(fields map[string]string)) map[string]string {
		fields := map[string]string{
			"type":           "service_account",
			"project_id":     "my-project",
			"private_key_id": "key1",
			"private_key":    pkcs8PEM,
			"client_email":   "ntfy@my-project.iam.gserviceaccount.com",
			"token_uri":      "https://oauth2.example.com/token",
		}
		change(fields)
		return fields
	}
	tests := []struct {
		name   string
		fields map[string]string
		ok     bool // The key file is accepted
		key    bool // Its key is usable
	}{
		{
			name: "valid",
			fields: valid(func(fields map[string]string) {
				// As it is
			}),
			ok:  true,
			key: true,
		},
		{
			name: "PKCS #1 key",
			fields: valid(func(fields map[string]string) {
				fields["private_key"] = pkcs1PEM
			}),
			ok:  true,
			key: true,
		},
		{
			name: "no token endpoint",
			fields: valid(func(fields map[string]string) {
				delete(fields, "token_uri")
			}),
			ok:  true,
			key: true,
		},
		{
			name: "not a service account",
			fields: valid(func(fields map[string]string) {
				fields["type"] = "authorized_user"
			}),
		},
		{
			name: "no project",
			fields: valid(func(fields map[string]string) {
				delete(fields, "project_id")
			}),
		},
		{
			name: "no private key", // A bad key fails the sends, not the start of the server
			fields: valid(func(fields map[string]string) {
				delete(fields, "private_key")
			}),
			ok: true,
		},
		{
			name: "private key is not PEM",
			fields: valid(func(fields map[string]string) {
				fields["private_key"] = "not a key"
			}),
			ok: true,
		},
		{
			name: "private key is not a key",
			fields: valid(func(fields map[string]string) {
				fields["private_key"] = string(pem.EncodeToMemory(&pem.Block{
					Type:  "PRIVATE KEY",
					Bytes: []byte("not a key"),
				}))
			}),
			ok: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b, err := json.Marshal(tt.fields)
			require.Nil(t, err)
			filename := filepath.Join(t.TempDir(), "key.json")
			require.Nil(t, os.WriteFile(filename, b, 0600))
			source, err := newTokenSource(filename, http.DefaultClient)
			if !tt.ok {
				require.NotNil(t, err)
				return
			}
			require.Nil(t, err)
			require.Equal(t, "my-project", source.projectID)
			require.Equal(t, "ntfy@my-project.iam.gserviceaccount.com", source.email)
			require.Equal(t, "key1", source.keyID)
			assertion, err := source.assertion(time.Now())
			if !tt.key {
				require.NotNil(t, err)
				_, err = source.Token(context.Background()) // Fails without asking the token endpoint
				require.NotNil(t, err)
				require.Contains(t, err.Error(), "invalid service account key")
				return
			}
			require.Nil(t, err)
			require.Equal(t, 3, len(strings.Split(assertion, ".")))
			require.True(t, key.Equal(source.key))
			if tt.fields["token_uri"] == "" {
				require.Equal(t, "https://oauth2.googleapis.com/token", source.tokenURL)
			} else {
				require.Equal(t, "https://oauth2.example.com/token", source.tokenURL)
			}
		})
	}
}

func TestNewTokenSource_KeyFileUnreadable(t *testing.T) {
	_, err := newTokenSource(filepath.Join(t.TempDir(), "does-not-exist.json"), http.DefaultClient)
	require.NotNil(t, err)

	filename := filepath.Join(t.TempDir(), "key.json")
	require.Nil(t, os.WriteFile(filename, []byte("not JSON"), 0600))
	_, err = newTokenSource(filename, http.DefaultClient)
	require.NotNil(t, err)
}

func setTokenExpiry(source *tokenSource, expires time.Time) {
	source.mu.Lock()
	defer source.mu.Unlock()
	source.expires = expires
}

func endTokenPause(source *tokenSource) {
	source.mu.Lock()
	defer source.mu.Unlock()
	source.retry = time.Time{}
}
