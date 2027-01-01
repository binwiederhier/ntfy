package fcm

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"heckel.io/ntfy/v2/firebase/fcm/errorutils"
	"heckel.io/ntfy/v2/firebase/fcm/fcmtest"
	"heckel.io/ntfy/v2/firebase/fcm/messaging"
)

func TestNewClient_SendsAsServiceAccount(t *testing.T) {
	server := fcmtest.NewServer(t)
	client, err := NewClient(server.KeyFile, WithEndpoint(server.URL))
	require.Nil(t, err)

	for i := 0; i < 3; i++ {
		name, err := client.Send(context.Background(), newTestMessage())
		require.Nil(t, err)
		require.Equal(t, "projects/test/messages/1", name)
	}

	requests := server.Requests()
	require.Equal(t, 3, len(requests))
	for _, r := range requests {
		require.Equal(t, http.MethodPost, r.Method)
		require.Equal(t, "/v1/projects/test/messages:send", r.Path)
		require.Equal(t, "Bearer token-1", r.Header.Get("Authorization"))
		require.Equal(t, "2", r.Header.Get("X-Goog-Api-Format-Version"))
		require.Equal(t, "fire-admin-go/4.23.0", r.Header.Get("X-Firebase-Client"))
		require.Equal(t, `{"message":{"topic":"mytopic","data":{"id":"abc"}}}`, r.Body)
	}
	require.Equal(t, 1, server.TokenRequests()) // The access token is reused
	require.Equal(t, 1, server.Connections())   // And so is the connection
}

func TestNewClient_SendDryRun(t *testing.T) {
	server := fcmtest.NewServer(t)
	client, err := NewClient(server.KeyFile, WithEndpoint(server.URL))
	require.Nil(t, err)

	_, err = client.SendDryRun(context.Background(), newTestMessage())
	require.Nil(t, err)
	require.Equal(t, `{"validate_only":true,"message":{"topic":"mytopic","data":{"id":"abc"}}}`, server.Requests()[0].Body)
}

func TestNewClient_ErrorResponse(t *testing.T) {
	server := fcmtest.NewServer(t)
	server.Handle(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "30")
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"error":{"code":404,"message":"Requested entity was not found.","status":"NOT_FOUND","details":[{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":"UNREGISTERED"}]}}`)
	})
	client, err := NewClient(server.KeyFile, WithEndpoint(server.URL))
	require.Nil(t, err)

	_, err = client.Send(context.Background(), newTestMessage())
	require.True(t, messaging.IsUnregistered(err))
	require.False(t, messaging.IsQuotaExceeded(err))
	resp := errorutils.HTTPResponse(err)
	require.Equal(t, http.StatusNotFound, resp.StatusCode)
	require.Equal(t, "30", resp.Header.Get("Retry-After"))
	require.Equal(t, 1, len(server.Requests())) // Not retried
}

func TestNewClient_ExpiredTokenIsReplaced(t *testing.T) {
	server := fcmtest.NewServer(t)
	server.SetTokenLifetime(5 * time.Second) // Too short to be used a second time
	client, err := NewClient(server.KeyFile, WithEndpoint(server.URL))
	require.Nil(t, err)

	for i := 0; i < 2; i++ {
		_, err := client.Send(context.Background(), newTestMessage())
		require.Nil(t, err)
	}
	requests := server.Requests()
	require.Equal(t, "Bearer token-1", requests[0].Header.Get("Authorization"))
	require.Equal(t, "Bearer token-2", requests[1].Header.Get("Authorization"))
}

func TestNewClient_TokenEndpointFails(t *testing.T) {
	server := fcmtest.NewServer(t)
	server.FailTokens(http.StatusInternalServerError)
	client, err := NewClient(server.KeyFile, WithEndpoint(server.URL))
	require.Nil(t, err)

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	_, err = client.Send(ctx, newTestMessage())
	require.NotNil(t, err)
	require.Equal(t, 0, len(server.Requests()))
	require.GreaterOrEqual(t, server.TokenRequests(), 1)
}

func TestNewClient_StalledTokenEndpointRespectsDeadline(t *testing.T) {
	server := fcmtest.NewServer(t)
	release := server.BlockTokens()
	t.Cleanup(release)
	client, err := NewClient(server.KeyFile, WithEndpoint(server.URL))
	require.Nil(t, err)

	// Each send gives up at its own deadline, also the ones waiting for another send's token request
	var wg sync.WaitGroup
	done := make(chan struct{})
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
			defer cancel()
			_, err := client.Send(ctx, newTestMessage())
			require.ErrorIs(t, err, context.DeadlineExceeded)
		}()
	}
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("sends are still waiting for the token endpoint")
	}
	require.Equal(t, 0, len(server.Requests()))
}

func TestNewTokenConfig_DefaultTokenURL(t *testing.T) {
	conf := newTokenConfig(&serviceAccountKey{
		ClientEmail: "ntfy@test.iam.gserviceaccount.com",
	})
	require.Equal(t, "https://oauth2.googleapis.com/token", conf.TokenURL)

	conf = newTokenConfig(&serviceAccountKey{
		TokenURI: "https://example.com/token",
	})
	require.Equal(t, "https://example.com/token", conf.TokenURL)
}

func TestNewClient_InvalidKeyFile(t *testing.T) {
	tests := []struct {
		name    string
		content string
		err     string
	}{
		{
			name:    "not JSON",
			content: "nope",
			err:     "invalid Firebase key file",
		},
		{
			name:    "not a service account",
			content: `{"type":"authorized_user","project_id":"test"}`,
			err:     "not a service account key",
		},
		{
			name:    "no project",
			content: `{"type":"service_account","client_email":"ntfy@test.iam.gserviceaccount.com"}`,
			err:     "project ID is required",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			filename := filepath.Join(t.TempDir(), "key.json")
			require.Nil(t, os.WriteFile(filename, []byte(tt.content), 0600))
			_, err := NewClient(filename)
			require.ErrorContains(t, err, tt.err)
		})
	}
	_, err := NewClient(filepath.Join(t.TempDir(), "missing.json"))
	require.ErrorIs(t, err, os.ErrNotExist)
}

func newTestMessage() *messaging.Message {
	return &messaging.Message{
		Topic: "mytopic",
		Data: map[string]string{
			"id": "abc",
		},
	}
}
