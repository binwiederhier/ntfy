// Package fcmtest provides a fake of the FCM HTTP v1 API and of Google's OAuth2 token endpoint,
// to test code that sends to FCM. This code is not meant to be used outside of tests.
package fcmtest

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// ProjectID is the project of the service account key that the fake accepts
const ProjectID = "test"

const (
	clientEmail = "ntfy@test.iam.gserviceaccount.com"
	keyID       = "key1"

	// The scopes of the Firebase Admin SDK, see FirebaseScopes in fcm/internal
	scope = "https://www.googleapis.com/auth/cloud-platform " +
		"https://www.googleapis.com/auth/datastore " +
		"https://www.googleapis.com/auth/devstorage.full_control " +
		"https://www.googleapis.com/auth/firebase " +
		"https://www.googleapis.com/auth/identitytoolkit " +
		"https://www.googleapis.com/auth/userinfo.email"

	sendPath      = "/v1/projects/" + ProjectID + "/messages:send"
	tokenPath     = "/token"
	grantType     = "urn:ietf:params:oauth:grant-type:jwt-bearer"
	tokenLifetime = time.Hour
)

var (
	testKey     *rsa.PrivateKey // Generating one takes a while, so all servers share it
	testKeyOnce sync.Once
)

// Request is a send request that the fake FCM endpoint received with a valid access token
type Request struct {
	Method string
	Path   string
	Header http.Header
	Body   string
}

// Server is a fake FCM endpoint, with a token endpoint and the service account key file to use it. It only
// accepts sends with an access token it issued, and only issues one for an assertion signed with that key.
type Server struct {
	URL           string // Of the FCM API, for fcm.WithEndpoint
	KeyFile       string // Service account key file, its token_uri is the fake token endpoint
	server        *httptest.Server
	handler       http.HandlerFunc     // Answers sends, see Handle
	tokenStatus   int                  // If set, the token endpoint fails with this status
	tokenBlock    chan struct{}        // If set, the token endpoint waits for it to be closed before it answers
	tokenLifetime time.Duration        // Of the access tokens, as told to the client
	tokens        map[string]time.Time // Issued access tokens and when they expire
	tokenRequests int
	connections   int
	requests      []*Request
	mu            sync.Mutex // Protects all fields below KeyFile
}

// NewServer starts a fake that answers every send with a success, until Handle is called
func NewServer(t *testing.T) *Server {
	s := &Server{
		tokenLifetime: tokenLifetime,
		tokens:        make(map[string]time.Time),
	}
	mux := http.NewServeMux()
	mux.HandleFunc(tokenPath, s.handleToken)
	mux.HandleFunc("/", s.handleSend)
	s.server = httptest.NewUnstartedServer(mux)
	s.server.Config.ConnState = s.countConnection
	s.server.Start()
	t.Cleanup(s.server.Close)
	s.URL = s.server.URL + "/v1"
	s.KeyFile = writeKeyFile(t, s.server.URL+tokenPath)
	return s
}

// writeKeyFile writes a service account key file with the given token endpoint, and returns its name
func writeKeyFile(t *testing.T, tokenURL string) string {
	der, err := x509.MarshalPKCS8PrivateKey(privateKey())
	if err != nil {
		t.Fatal(err)
	}
	block := &pem.Block{
		Type:  "PRIVATE KEY",
		Bytes: der,
	}
	key, err := json.Marshal(map[string]string{
		"type":           "service_account",
		"project_id":     ProjectID,
		"private_key_id": keyID,
		"private_key":    string(pem.EncodeToMemory(block)),
		"client_email":   clientEmail,
		"token_uri":      tokenURL,
	})
	if err != nil {
		t.Fatal(err)
	}
	filename := filepath.Join(t.TempDir(), "firebase-key.json")
	if err := os.WriteFile(filename, key, 0600); err != nil {
		t.Fatal(err)
	}
	return filename
}

// Handle makes fn answer the sends from now on, instead of a success
func (s *Server) Handle(fn http.HandlerFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.handler = fn
}

// FailTokens makes the token endpoint fail with the given status, or work again if it is 0
func (s *Server) FailTokens(status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tokenStatus = status
}

// BlockTokens makes the token endpoint wait before it answers, like a stalled one, until release is called
func (s *Server) BlockTokens() (release func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	block := make(chan struct{})
	s.tokenBlock = block
	return func() {
		close(block)
	}
}

// SetTokenLifetime sets how long the access tokens issued from now on are valid
func (s *Server) SetTokenLifetime(lifetime time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tokenLifetime = lifetime
}

// Requests returns the sends received so far, without the ones rejected for their access token
func (s *Server) Requests() []*Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append(make([]*Request, 0), s.requests...)
}

// TokenRequests returns how many requests the token endpoint got so far
func (s *Server) TokenRequests() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tokenRequests
}

// Connections returns how many connections were opened to the fake so far
func (s *Server) Connections() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.connections
}

func (s *Server) countConnection(_ net.Conn, state http.ConnState) {
	if state == http.StateNew {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.connections++
	}
}

// handleToken issues an access token for a valid assertion, like https://oauth2.googleapis.com/token
func (s *Server) handleToken(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.tokenRequests++
	block := s.tokenBlock
	s.mu.Unlock()
	if block != nil {
		<-block
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if s.tokenStatus != 0 {
		w.WriteHeader(s.tokenStatus)
		fmt.Fprint(w, `{"error":"internal_failure","error_description":"Token endpoint is down"}`)
		return
	}
	audience := s.server.URL + tokenPath
	if err := verifyTokenRequest(r, audience); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprintf(w, `{"error":"invalid_grant","error_description":%q}`, err.Error())
		return
	}
	token := fmt.Sprintf("token-%d", len(s.tokens)+1)
	s.tokens[token] = time.Now().Add(s.tokenLifetime)
	fmt.Fprintf(w, `{"access_token":%q,"expires_in":%d,"token_type":"Bearer"}`, token, int(s.tokenLifetime.Seconds()))
}

// handleSend records a send that has a valid access token, and answers it
func (s *Server) handleSend(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	expires, ok := s.tokens[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
	handler := s.handler
	valid := ok && time.Now().Before(expires) && r.URL.Path == sendPath && r.Method == http.MethodPost
	if valid {
		request := &Request{
			Method: r.Method,
			Path:   r.URL.RequestURI(),
			Header: r.Header.Clone(),
			Body:   string(body),
		}
		s.requests = append(s.requests, request)
	}
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if !valid {
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"error":{"code":401,"message":"Request had invalid authentication credentials.","status":"UNAUTHENTICATED"}}`)
		return
	} else if handler != nil {
		handler(w, r)
		return
	}
	fmt.Fprintf(w, `{"name":"projects/%s/messages/1"}`, ProjectID)
}

// verifyTokenRequest checks the grant and its assertion: an RS256 JWT of the service account, signed with its key
func verifyTokenRequest(r *http.Request, audience string) error {
	if r.Method != http.MethodPost {
		return fmt.Errorf("unexpected method %s", r.Method)
	} else if r.PostFormValue("grant_type") != grantType {
		return fmt.Errorf("unexpected grant type %s", r.PostFormValue("grant_type"))
	}
	parts := strings.Split(r.PostFormValue("assertion"), ".")
	if len(parts) != 3 {
		return fmt.Errorf("assertion is not a JWT")
	}
	var header struct {
		Algorithm string `json:"alg"`
		Type      string `json:"typ"`
		KeyID     string `json:"kid"`
	}
	var claims struct {
		Issuer   string `json:"iss"`
		Scope    string `json:"scope"`
		Audience string `json:"aud"`
		IssuedAt int64  `json:"iat"`
		Expires  int64  `json:"exp"`
	}
	if err := decodeSegment(parts[0], &header); err != nil {
		return err
	} else if err := decodeSegment(parts[1], &claims); err != nil {
		return err
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return err
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(&privateKey().PublicKey, crypto.SHA256, digest[:], signature); err != nil {
		return fmt.Errorf("invalid signature: %w", err)
	}
	now := time.Now().Unix()
	switch {
	case header.Algorithm != "RS256" || header.Type != "JWT" || header.KeyID != keyID:
		return fmt.Errorf("unexpected header %+v", header)
	case claims.Issuer != clientEmail || claims.Scope != scope || claims.Audience != audience:
		return fmt.Errorf("unexpected claims %+v", claims)
	case claims.IssuedAt > now || claims.Expires <= now || claims.Expires-claims.IssuedAt > 3600:
		return fmt.Errorf("unexpected validity %+v", claims)
	}
	return nil
}

func decodeSegment(segment string, v any) error {
	b, err := base64.RawURLEncoding.DecodeString(segment)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func privateKey() *rsa.PrivateKey {
	testKeyOnce.Do(func() {
		key, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			panic(err)
		}
		testKey = key
	})
	return testKey
}
