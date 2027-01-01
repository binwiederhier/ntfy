// Package fcm creates clients for the FCM HTTP v1 API (Firebase Cloud Messaging). The client is the
// messaging part of the Firebase Admin SDK, copied into the directories below this one, see README.md.
package fcm

import (
	"cmp"
	"context"
	_ "embed" // For the SDK version
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/jwt"
	"heckel.io/ntfy/v2/firebase/fcm/internal"
	"heckel.io/ntfy/v2/firebase/fcm/messaging"
)

const (
	serviceAccountType = "service_account"
	defaultTokenURL    = "https://oauth2.googleapis.com/token" // If the key file has none
	requestTimeout     = 30 * time.Second                      // Of one attempt, or of getting an access token
	idleConnsPerHost   = 100                                   // Go keeps 2 by default, far too few for concurrent sends on HTTP/1.1
	http2PingTimeout   = 31 * time.Second                      // A silent HTTP/2 connection is pinged, and closed if it is dead
)

var (
	//go:embed GENERATED_FROM
	sdkVersion string // Of the copied SDK, sent along like the SDK does

	errNoServiceAccount = errors.New("not a service account key")
)

// Option configures a client
type Option func(c *config)

type config struct {
	endpoint string
}

// serviceAccountKey is the key file of a service account, as downloaded from the Firebase console
type serviceAccountKey struct {
	Type         string `json:"type"`
	ProjectID    string `json:"project_id"`
	PrivateKeyID string `json:"private_key_id"`
	PrivateKey   string `json:"private_key"`
	ClientEmail  string `json:"client_email"`
	TokenURI     string `json:"token_uri"`
}

// NewClient creates a client that sends as the service account of the given key file, to its project.
// All its sends share one HTTP client, and with that the connections and the access token.
func NewClient(keyFile string, opts ...Option) (*messaging.Client, error) {
	conf := &config{}
	for _, opt := range opts {
		opt(conf)
	}
	key, err := readServiceAccountKey(keyFile)
	if err != nil {
		return nil, err
	}
	messagingConf := &internal.MessagingConfig{
		ProjectID: key.ProjectID,
		Version:   strings.TrimPrefix(strings.TrimSpace(sdkVersion), "v"),
	}
	return messaging.NewClient(newHTTPClient(key), messagingConf, conf.endpoint)
}

// WithEndpoint sets the URL of the FCM API, for tests
func WithEndpoint(endpoint string) Option {
	return func(c *config) {
		c.endpoint = endpoint
	}
}

func readServiceAccountKey(keyFile string) (*serviceAccountKey, error) {
	b, err := os.ReadFile(keyFile)
	if err != nil {
		return nil, err
	}
	var key serviceAccountKey
	if err := json.Unmarshal(b, &key); err != nil {
		return nil, fmt.Errorf("invalid Firebase key file: %w", err)
	} else if key.Type != serviceAccountType {
		return nil, errNoServiceAccount
	}
	return &key, nil
}

// newHTTPClient creates an HTTP client that adds the service account's access token to each request
func newHTTPClient(key *serviceAccountKey) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost = idleConnsPerHost
	transport.HTTP2 = &http.HTTP2Config{
		SendPingTimeout: http2PingTimeout,
	}
	return &http.Client{
		Transport: &authTransport{
			base:      transport,
			tokenConf: newTokenConfig(key),
			fetching:  make(chan struct{}, 1),
		},
		Timeout: requestTimeout,
	}
}

// authTransport adds the access token to each request. It is what oauth2.Transport does, except that
// getting a token ends with the request's context, so that a stalled token endpoint cannot hold up a
// send beyond its deadline.
type authTransport struct {
	base      http.RoundTripper
	tokenConf *jwt.Config
	token     *oauth2.Token
	fetching  chan struct{} // Held while reading or replacing the token, so that only one request fetches it
}

type roundTripFunc func(req *http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

// RoundTrip sends the request with the access token, which it fetches first if there is no valid one
func (t *authTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	token, err := t.validToken(req.Context())
	if err != nil {
		if req.Body != nil {
			req.Body.Close()
		}
		return nil, err
	}
	req = req.Clone(req.Context())
	token.SetAuthHeader(req)
	return t.base.RoundTrip(req)
}

func (t *authTransport) validToken(ctx context.Context) (*oauth2.Token, error) {
	select {
	case t.fetching <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-t.fetching }()
	if t.token.Valid() {
		return t.token, nil
	}
	// The jwt package sends its request without a context, so we add ours on the way out
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	tokenClient := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return t.base.RoundTrip(req.WithContext(ctx))
		}),
	}
	token, err := t.tokenConf.TokenSource(context.WithValue(ctx, oauth2.HTTPClient, tokenClient)).Token()
	if err != nil {
		return nil, err
	}
	t.token = token
	return token, nil
}

func newTokenConfig(key *serviceAccountKey) *jwt.Config {
	return &jwt.Config{
		Email:        key.ClientEmail,
		PrivateKey:   []byte(key.PrivateKey),
		PrivateKeyID: key.PrivateKeyID,
		Scopes:       internal.FirebaseScopes,
		TokenURL:     cmp.Or(key.TokenURI, defaultTokenURL),
	}
}
