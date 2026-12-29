// Package fcm creates clients for the FCM HTTP v1 API (Firebase Cloud Messaging). The client is the
// messaging part of the Firebase Admin SDK, copied into the directories below this one, see README.md.
package fcm

import (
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
	"heckel.io/ntfy/v2/fcm/internal"
	"heckel.io/ntfy/v2/fcm/messaging"
)

const (
	serviceAccountType = "service_account"
	requestTimeout     = 30 * time.Second // Of one attempt, or of getting an access token
	idleConnsPerHost   = 100              // Go keeps 2 by default, far too few for concurrent sends on HTTP/1.1
	http2PingTimeout   = 31 * time.Second // A silent HTTP/2 connection is pinged, and closed if it is dead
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

// newHTTPClient creates an HTTP client that adds the service account's access token to each request.
// The token is fetched on the first request, and again when it expires.
func newHTTPClient(key *serviceAccountKey) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost = idleConnsPerHost
	transport.HTTP2 = &http.HTTP2Config{
		SendPingTimeout: http2PingTimeout,
	}
	tokenClient := &http.Client{
		Transport: transport,
		Timeout:   requestTimeout,
	}
	tokenConf := &jwt.Config{
		Email:        key.ClientEmail,
		PrivateKey:   []byte(key.PrivateKey),
		PrivateKeyID: key.PrivateKeyID,
		Scopes:       internal.FirebaseScopes,
		TokenURL:     key.TokenURI,
	}
	tokenSource := tokenConf.TokenSource(context.WithValue(context.Background(), oauth2.HTTPClient, tokenClient))
	return &http.Client{
		Transport: &oauth2.Transport{
			Source: tokenSource,
			Base:   transport,
		},
		Timeout: requestTimeout,
	}
}
