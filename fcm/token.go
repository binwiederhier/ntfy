package fcm

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

const (
	defaultTokenURL    = "https://oauth2.googleapis.com/token"
	serviceAccountType = "service_account"
	messagingScope     = "https://www.googleapis.com/auth/firebase.messaging"
	assertionGrantType = "urn:ietf:params:oauth:grant-type:jwt-bearer"
	assertionAlgorithm = "RS256"
	assertionType      = "JWT"
	assertionLifetime  = time.Hour
	assertionBackdate  = 10 * time.Second // Tolerates a clock that runs a little ahead of Google's

	tokenRefreshBefore = 5 * time.Minute  // A token is replaced this long before it expires
	tokenRefreshPause  = 10 * time.Second // After a failed fetch, the token endpoint is left alone this long
	tokenResponseLimit = 64 * 1024
)

// tokenSource provides the access tokens of a service account for FCM: it signs a JWT with the account's
// key, exchanges it for an access token (RFC 7523), and keeps that until shortly before it expires
type tokenSource struct {
	projectID string
	email     string
	keyID     string
	keyPEM    string
	tokenURL  string
	http      *http.Client
	key       *rsa.PrivateKey // Parsed from keyPEM when first used, see privateKey
	keyErr    error
	keyOnce   sync.Once
	token     string
	expires   time.Time
	err       error         // Of the last fetch, if it failed
	retry     time.Time     // Earliest next fetch after a failed one
	fetching  chan struct{} // Holds an element while a caller fetches a token, so there is one fetch at a time
	mu        sync.Mutex    // Protects token, expires and retry
}

// newTokenSource reads the service account key file. A bad key or client email in it fails the sends,
// not the start of the server, as with the Firebase Admin SDK before.
func newTokenSource(keyFile string, httpClient *http.Client) (*tokenSource, error) {
	b, err := os.ReadFile(keyFile)
	if err != nil {
		return nil, err
	}
	var account serviceAccountKey
	if err := json.Unmarshal(b, &account); err != nil {
		return nil, fmt.Errorf("invalid service account key file %s: %w", keyFile, err)
	} else if account.Type != serviceAccountType {
		return nil, fmt.Errorf("invalid service account key file %s: type is %q, not %q", keyFile, account.Type, serviceAccountType)
	} else if account.ProjectID == "" {
		return nil, fmt.Errorf("invalid service account key file %s: project_id is required", keyFile)
	}
	tokenURL := account.TokenURI
	if tokenURL == "" {
		tokenURL = defaultTokenURL
	}
	return &tokenSource{
		projectID: account.ProjectID,
		email:     account.ClientEmail,
		keyID:     account.PrivateKeyID,
		keyPEM:    account.PrivateKey,
		tokenURL:  tokenURL,
		http:      httpClient,
		fetching:  make(chan struct{}, 1),
	}, nil
}

// Token returns a valid access token. One that expires soon is still returned, while a new one is fetched
// in the background. Without a valid one, callers wait for the one fetch, and a failure is remembered
// for a moment, so that not everybody repeats it.
func (s *tokenSource) Token(ctx context.Context) (string, error) {
	token, valid, fresh, err := s.cached()
	if valid && !fresh {
		select {
		case s.fetching <- struct{}{}:
			go s.refresh()
		default:
		}
	}
	if valid || err != nil {
		return token, err
	}
	select {
	case s.fetching <- struct{}{}:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	defer func() {
		<-s.fetching
	}()
	if token, valid, _, err := s.cached(); valid || err != nil {
		return token, err // Somebody else tried while we waited
	}
	return s.update(s.fetch(ctx, time.Now()))
}

// Invalidate drops the token if it is still the one in use, because FCM did not accept it
func (s *tokenSource) Invalidate(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.token == token {
		s.token = ""
	}
}

// refresh replaces a token that is still valid. It is not tied to a send, the HTTP client's timeout ends it.
func (s *tokenSource) refresh() {
	defer func() {
		<-s.fetching
	}()
	s.update(s.fetch(context.Background(), time.Now()))
}

// update records the result of a fetch: the new token, or the failure and when to try again
func (s *tokenSource) update(token string, expires time.Time, err error) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.err = err
	if err != nil {
		s.retry = time.Now().Add(tokenRefreshPause)
		return "", err
	}
	s.token, s.expires = token, expires
	return token, nil
}

// cached returns the last token, whether it is valid, and whether it is fresh, i.e. not due for a refresh.
// Without a valid token, it returns the error of the last fetch, until it is time to try again.
func (s *tokenSource) cached() (token string, valid bool, fresh bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	paused := now.Before(s.retry)
	if s.token == "" || !now.Before(s.expires) {
		if paused {
			return "", false, false, s.err
		}
		return "", false, false, nil
	}
	return s.token, true, paused || now.Before(s.expires.Add(-tokenRefreshBefore)), nil
}

// fetch exchanges a newly signed assertion for an access token
func (s *tokenSource) fetch(ctx context.Context, now time.Time) (string, time.Time, error) {
	assertion, err := s.assertion(now)
	if err != nil {
		return "", time.Time{}, err
	}
	form := url.Values{
		"grant_type": []string{assertionGrantType},
		"assertion":  []string{assertion},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", time.Time{}, err
	}
	req.Header.Set(headerContentType, "application/x-www-form-urlencoded")
	resp, err := s.http.Do(req)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("unable to get access token: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, tokenResponseLimit))
	if err != nil {
		return "", time.Time{}, fmt.Errorf("unable to get access token: %w", err)
	} else if resp.StatusCode != http.StatusOK {
		return "", time.Time{}, fmt.Errorf("unable to get access token: unexpected http response with status: %d\n%s", resp.StatusCode, string(body))
	}
	var token tokenResponse
	if err := json.Unmarshal(body, &token); err != nil {
		return "", time.Time{}, fmt.Errorf("unable to get access token: %w", err)
	} else if token.AccessToken == "" || token.ExpiresIn <= 0 {
		return "", time.Time{}, errors.New("unable to get access token: response has no token or no lifetime")
	}
	expires := now.Round(0).Add(time.Duration(token.ExpiresIn) * time.Second) // Wall clock: a suspended host ages it, too
	return token.AccessToken, expires, nil
}

// assertion returns a JWT that asks for the FCM scope, signed with the service account's key
func (s *tokenSource) assertion(now time.Time) (string, error) {
	key, err := s.privateKey()
	if err != nil {
		return "", err
	}
	header, err := json.Marshal(&assertionHeader{
		Algorithm: assertionAlgorithm,
		Type:      assertionType,
		KeyID:     s.keyID,
	})
	if err != nil {
		return "", err
	}
	issued := now.Add(-assertionBackdate)
	claims, err := json.Marshal(&assertionClaims{
		Issuer:   s.email,
		Scope:    messagingScope,
		Audience: s.tokenURL,
		IssuedAt: issued.Unix(),
		Expires:  issued.Add(assertionLifetime).Unix(),
	})
	if err != nil {
		return "", err
	}
	payload := base64.RawURLEncoding.EncodeToString(header) + "." + base64.RawURLEncoding.EncodeToString(claims)
	digest := sha256.Sum256([]byte(payload))
	signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		return "", err
	}
	return payload + "." + base64.RawURLEncoding.EncodeToString(signature), nil
}

// privateKey returns the service account's key, parsed when first used
func (s *tokenSource) privateKey() (*rsa.PrivateKey, error) {
	s.keyOnce.Do(func() {
		s.key, s.keyErr = parsePrivateKey(s.keyPEM)
	})
	if s.keyErr != nil {
		return nil, fmt.Errorf("unable to get access token: invalid service account key: %w", s.keyErr)
	}
	return s.key, nil
}

// parsePrivateKey reads an RSA key in PEM; Google's key files have it as PKCS #8
func parsePrivateKey(s string) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode([]byte(s))
	if block == nil {
		return nil, errors.New("private key is not PEM encoded")
	}
	if key, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return key, nil
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("private key is not a PKCS #8 or PKCS #1 key: %w", err)
	}
	key, ok := parsed.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("private key is not an RSA key")
	}
	return key, nil
}
