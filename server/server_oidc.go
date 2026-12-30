package server

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
	"heckel.io/ntfy/v2/user"
)

const (
	oidcStart    = "/v1/account/oidc/start"
	oidcCallback = "/v1/account/oidc/callback"
	oidcFinish   = "/v1/account/oidc/finish"
	oidcLifetime = 5 * time.Minute
	oidcTicket   = "__Host-ntfy-oidc-login-"
)

type oidcLogin struct {
	issuer  string
	origin  string
	client  oauth2.Config
	users   map[string]string
	mu      sync.Mutex
	pending map[string]oidcAttempt

	transport       http.RoundTripper
	discoveryMu     sync.Mutex
	provider        *oidc.Provider
	endpoint        oauth2.Endpoint
	discoveredUntil time.Time
}

type oidcAttempt struct {
	prefix    string
	expires   time.Time
	browser   string
	nonce     string
	verifier  string
	provider  *oidc.Provider
	authStyle oauth2.AuthStyle
	username  string
}

func newOIDCLogin(c *Config, transport http.RoundTripper) (*oidcLogin, error) {
	if c.OIDCIssuer == "" && c.OIDCClientID == "" && c.OIDCClientSecret == "" && len(c.OIDCUsers) == 0 {
		return nil, nil
	}
	if !c.EnableLogin {
		return nil, errors.New("OIDC requires enable-login")
	}
	if c.WebRoot == "" {
		return nil, errors.New("OIDC requires the web app")
	}
	if c.ClusterListen != "" {
		return nil, errors.New("OIDC requires a single server without cluster-listen")
	}
	if !oidcHTTPS(c.BaseURL) || strings.ContainsAny(c.BaseURL, "?#") {
		return nil, errors.New("OIDC requires an HTTPS base-url without a query or fragment")
	}
	origin, _ := url.Parse(c.BaseURL)
	if origin.Path != "" {
		return nil, errors.New("OIDC requires a base-url without a path")
	}
	if !oidcHTTPS(c.OIDCIssuer) || strings.ContainsAny(c.OIDCIssuer, "?#") {
		return nil, errors.New("OIDC requires an HTTPS oidc-issuer without a query or fragment")
	}
	if c.OIDCClientID == "" {
		return nil, errors.New("OIDC requires oidc-client-id")
	}
	if c.OIDCClientSecret == "" {
		return nil, errors.New("OIDC requires oidc-client-secret")
	}
	if len(c.OIDCUsers) == 0 {
		return nil, errors.New("OIDC requires oidc-users")
	}
	login := &oidcLogin{
		origin:    c.BaseURL,
		issuer:    c.OIDCIssuer,
		transport: transport,
		client: oauth2.Config{
			ClientID:     c.OIDCClientID,
			ClientSecret: c.OIDCClientSecret,
			RedirectURL:  c.BaseURL + oidcCallback,
			Scopes:       []string{oidc.ScopeOpenID},
		},
		users:   make(map[string]string),
		pending: make(map[string]oidcAttempt),
	}
	for _, entry := range c.OIDCUsers {
		username, subject, ok := strings.Cut(entry, ":")
		if !ok || username == "" || subject == "" {
			return nil, errors.New("oidc-users entries must use username:subject")
		}
		if login.users[subject] != "" {
			return nil, errors.New("oidc-users contains a duplicate subject")
		}
		if !slices.ContainsFunc(c.AuthUsers, func(u *user.User) bool {
			return u.Name == username && u.IsUser() && u.Provisioned
		}) {
			return nil, errors.New("oidc-users must reference provisioned, non-admin users")
		}
		login.users[subject] = username
	}
	return login, nil
}

func oidcHTTPS(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && u.Fragment == ""
}

func (l *oidcLogin) reserve(key string, prefix string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	count := 0
	for k, attempt := range l.pending {
		if !attempt.expires.After(now) {
			delete(l.pending, k)
		} else if attempt.prefix == prefix {
			count++
		}
	}
	if count >= 8 || len(l.pending) >= 1024 {
		return false
	}
	l.pending[key] = oidcAttempt{prefix: prefix, expires: now.Add(oidcLifetime)}
	return true
}

func (l *oidcLogin) release(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.pending, key)
}

func (l *oidcLogin) claim(key, browser, next string) (oidcAttempt, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	a, ok := l.pending[key]
	if !ok || a.browser != browser || !a.expires.After(time.Now()) {
		return oidcAttempt{}, false
	}
	delete(l.pending, key)
	// Keep the slot reserved while the provider exchanges the code.
	if next != "" {
		l.pending[next] = oidcAttempt{prefix: a.prefix, expires: time.Now().Add(time.Minute)}
	}
	return a, true
}

func oidcCookie(w http.ResponseWriter, name, value string, seconds int) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: seconds})
}

// These requests carry authorization codes, cookies and login tickets.
func isOIDCPath(path string) bool {
	return path == oidcStart || path == oidcCallback || path == oidcFinish
}

func (s *Server) handleOIDC(w http.ResponseWriter, r *http.Request, v *visitor) error {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	l := s.oidc
	if l == nil {
		return errHTTPNotFound
	}
	if "https://"+r.Host != l.origin || r.URL.EscapedPath() != r.URL.Path {
		return errHTTPBadRequest
	}
	if d := v.RequestAllowed(); !d.OK {
		return errHTTPTooManyRequestsLimitRequests.WithLimitDecision(d)
	}
	if d := v.AuthAllowed(); !d.OK {
		return errHTTPTooManyRequestsLimitAuthFailure.WithLimitDecision(d)
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	client := &http.Client{
		Timeout:       10 * time.Second,
		Transport:     oidcTransport{l.transport},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	ctx = oidc.ClientContext(ctx, client)
	switch {
	case r.Method == http.MethodGet && r.URL.Path == oidcStart && r.URL.RawQuery == "":
		state := rand.Text()
		if !l.reserve(state, v.MaskedIP()) {
			return errHTTPTooManyRequestsLimitAccountActions
		}
		if reason := l.start(ctx, w, state); reason != "" {
			l.release(state)
			oidcFailed(w, r, v, reason)
		}
		return nil
	case r.Method == http.MethodGet && r.URL.Path == oidcCallback:
		if reason := l.callback(ctx, w, r); reason != "" {
			oidcFailed(w, r, v, reason)
		}
		return nil
	case r.Method == http.MethodPost && r.URL.Path == oidcFinish && r.URL.RawQuery == "" && r.Header.Get("Origin") == l.origin:
		ticket := r.Header.Get("X-OIDC-Login")
		cookie, err := r.Cookie(oidcTicket + ticket)
		if err != nil {
			return errHTTPBadRequest
		}
		a, ok := l.claim(ticket, cookie.Value, "")
		if !ok || a.username == "" {
			return errHTTPBadRequest
		}
		oidcCookie(w, oidcTicket+ticket, "", -1)
		u, err := s.userManager.User(a.username)
		if err != nil || !u.Provisioned || !u.IsUser() || u.Deleted {
			return errHTTPBadRequest
		}
		logvr(v, r).Tag(tagAccount).Info("Logging in user %s", u.Name)
		return s.issueLogin(w, u, v)
	}
	return errHTTPBadRequest
}

// Log only fixed reasons. Provider errors can contain credentials or response bodies.
func oidcFailed(w http.ResponseWriter, r *http.Request, v *visitor, reason string) {
	logvr(v, r).Tag(tagAccount).Info("OIDC login failed: %s", reason)
	w.Header().Set("Location", "/login?oidc_error=1")
	w.WriteHeader(http.StatusSeeOther)
}

// Discovery and JWKS are read into memory by go-oidc. Reject oversized responses
// even when the provider uses chunked transfer encoding.
type oidcTransport struct {
	base http.RoundTripper
}

func (t oidcTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	response, err := t.base.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	response.Body = &oidcBody{Reader: io.LimitReader(response.Body, 1<<20), Closer: response.Body}
	return response, nil
}

type oidcBody struct {
	io.Reader
	io.Closer
}

// Serialize discovery without blocking claims or reservations. Cache only validated metadata.
func (l *oidcLogin) discover(ctx context.Context) (*oidc.Provider, oauth2.Endpoint, string) {
	l.discoveryMu.Lock()
	defer l.discoveryMu.Unlock()
	if ctx.Err() != nil {
		return nil, oauth2.Endpoint{}, "discovery timed out"
	}
	if time.Now().Before(l.discoveredUntil) {
		return l.provider, l.endpoint, ""
	}
	provider, err := oidc.NewProvider(ctx, l.issuer)
	if err != nil {
		return nil, oauth2.Endpoint{}, "discovery failed"
	}
	var metadata struct {
		Methods []string `json:"code_challenge_methods_supported"`
		Keys    string   `json:"jwks_uri"`
		Auth    []string `json:"token_endpoint_auth_methods_supported"`
	}
	endpoint := provider.Endpoint()
	if provider.Claims(&metadata) != nil {
		return nil, oauth2.Endpoint{}, "invalid provider metadata"
	}
	if !slices.Contains(metadata.Methods, "S256") {
		return nil, oauth2.Endpoint{}, "provider does not advertise S256"
	}
	if !oidcHTTPS(metadata.Keys) || !oidcHTTPS(endpoint.AuthURL) || !oidcHTTPS(endpoint.TokenURL) {
		return nil, oauth2.Endpoint{}, "provider endpoints require HTTPS"
	}
	endpoint.AuthStyle = oauth2.AuthStyleInHeader
	if len(metadata.Auth) > 0 && !slices.Contains(metadata.Auth, "client_secret_basic") {
		if !slices.Contains(metadata.Auth, "client_secret_post") {
			return nil, oauth2.Endpoint{}, "unsupported client authentication"
		}
		endpoint.AuthStyle = oauth2.AuthStyleInParams
	}
	l.provider = provider
	l.endpoint = endpoint
	l.discoveredUntil = time.Now().Add(time.Minute)
	return provider, endpoint, ""
}

func (l *oidcLogin) start(ctx context.Context, w http.ResponseWriter, state string) string {
	provider, endpoint, reason := l.discover(ctx)
	if reason != "" {
		return reason
	}
	client := l.client
	client.Endpoint = endpoint
	a := oidcAttempt{
		expires:   time.Now().Add(oidcLifetime),
		browser:   rand.Text(),
		nonce:     rand.Text(),
		verifier:  oauth2.GenerateVerifier(),
		provider:  provider,
		authStyle: endpoint.AuthStyle,
	}
	l.mu.Lock()
	a.prefix = l.pending[state].prefix
	l.pending[state] = a
	l.mu.Unlock()
	oidcCookie(w, "__Host-ntfy-oidc-"+state, a.browser, int(oidcLifetime.Seconds()))
	w.Header().Set("Location", client.AuthCodeURL(state, oidc.Nonce(a.nonce), oauth2.S256ChallengeOption(a.verifier)))
	w.WriteHeader(http.StatusFound)
	return ""
}

func (l *oidcLogin) callback(ctx context.Context, w http.ResponseWriter, r *http.Request) string {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || q.Get("state") == "" || q.Has("auth") {
		return "invalid callback"
	}
	for _, values := range q {
		if len(values) != 1 {
			return "duplicate callback parameter"
		}
	}
	name := "__Host-ntfy-oidc-" + q.Get("state")
	cookie, err := r.Cookie(name)
	if err != nil {
		return "missing browser cookie"
	}
	ticket := rand.Text()
	a, ok := l.claim(q.Get("state"), cookie.Value, ticket)
	if !ok || a.provider == nil {
		return "invalid or expired state"
	}
	completed := false
	defer func() {
		if !completed {
			l.release(ticket)
		}
	}()
	oidcCookie(w, name, "", -1)
	if q.Has("error") {
		return "authorization denied"
	}
	if q.Get("code") == "" {
		return "missing authorization code"
	}
	if q.Has("iss") && q.Get("iss") != l.issuer {
		return "unexpected callback issuer"
	}
	client := l.client
	client.Endpoint = a.provider.Endpoint()
	client.Endpoint.AuthStyle = a.authStyle
	token, err := client.Exchange(ctx, q.Get("code"), oauth2.VerifierOption(a.verifier))
	if err != nil {
		return "token exchange failed"
	}
	raw, ok := token.Extra("id_token").(string)
	if !ok {
		return "missing ID token"
	}
	verifier := a.provider.Verifier(&oidc.Config{ClientID: client.ClientID, SupportedSigningAlgs: []string{"RS256", "ES256", "PS256", "EdDSA"}})
	id, err := verifier.Verify(ctx, raw)
	now := time.Now()
	if err != nil {
		return "ID token verification failed"
	}
	if id.Issuer != l.issuer {
		return "unexpected issuer"
	}
	if id.Nonce != a.nonce {
		return "nonce mismatch"
	}
	if id.IssuedAt.IsZero() || id.IssuedAt.After(now.Add(time.Minute)) || id.IssuedAt.Before(now.Add(-oidcLifetime)) {
		return "invalid ID token issue time"
	}
	if !id.Expiry.After(now) {
		return "expired ID token"
	}
	var claims map[string]json.RawMessage
	if id.Claims(&claims) != nil {
		return "invalid claims"
	}
	if len(id.Audience) != 1 {
		return "expected a single audience"
	}
	// JWT claim names are case-sensitive. Reject aliases that Go's JSON
	// decoder could have folded onto a field used by go-oidc.
	for name := range claims {
		for _, standard := range []string{"iss", "sub", "aud", "exp", "iat", "nbf", "nonce", "at_hash"} {
			if name != standard && strings.EqualFold(name, standard) {
				return "invalid claim name"
			}
		}
	}
	if id.AccessTokenHash != "" && id.VerifyAccessToken(token.AccessToken) != nil {
		return "invalid access token hash"
	}
	if raw, present := claims["azp"]; present {
		var party string
		if json.Unmarshal(raw, &party) != nil || party != client.ClientID {
			return "invalid authorized party"
		}
	}
	username := l.users[id.Subject]
	if username == "" {
		return "unmapped subject"
	}
	browser := rand.Text()
	l.mu.Lock()
	l.pending[ticket] = oidcAttempt{prefix: a.prefix, expires: time.Now().Add(time.Minute), username: username, browser: browser}
	l.mu.Unlock()
	completed = true
	oidcCookie(w, oidcTicket+ticket, browser, 60)
	w.Header().Set("Location", "/login?oidc="+ticket)
	w.WriteHeader(http.StatusSeeOther)
	return ""
}
