package server

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/netip"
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
	issuer           string
	origin           string
	client           oauth2.Config
	users            map[string]string
	passwordDisabled map[string]struct{}
	mu               sync.Mutex
	pending          map[string]oidcAttempt
}

type oidcAttempt struct {
	ip        netip.Addr
	expires   time.Time
	browser   string
	nonce     string
	verifier  string
	provider  *oidc.Provider
	authStyle oauth2.AuthStyle
	username  string
}

func newOIDCLogin(c *Config) (*oidcLogin, error) {
	if c.OIDCIssuer == "" && c.OIDCClientID == "" && c.OIDCClientSecret == "" && len(c.OIDCUsers) == 0 && !c.OIDCDisablePasswordLogin {
		return nil, nil
	}
	if !c.EnableLogin || c.WebRoot == "" || c.ClusterListen != "" || !oidcHTTPS(c.BaseURL) || !oidcHTTPS(c.OIDCIssuer) || c.OIDCClientID == "" || c.OIDCClientSecret == "" || len(c.OIDCUsers) == 0 {
		return nil, errors.New("OIDC requires a single server with web UI, enable-login, HTTPS base-url and issuer, client credentials and oidc-users")
	}
	origin, _ := url.Parse(c.BaseURL)
	if origin.Path != "" || strings.ContainsAny(c.BaseURL+c.OIDCIssuer, "?#") {
		return nil, errors.New("invalid OIDC base-url or issuer")
	}
	login := &oidcLogin{
		origin: c.BaseURL, issuer: c.OIDCIssuer,
		client: oauth2.Config{ClientID: c.OIDCClientID, ClientSecret: c.OIDCClientSecret, RedirectURL: c.BaseURL + oidcCallback, Scopes: []string{oidc.ScopeOpenID}},
		users:  make(map[string]string), pending: make(map[string]oidcAttempt),
	}
	if c.OIDCDisablePasswordLogin {
		login.passwordDisabled = make(map[string]struct{})
	}
	for _, entry := range c.OIDCUsers {
		username, subject, ok := strings.Cut(entry, ":")
		if !ok || subject == "" || login.users[subject] != "" || !slices.ContainsFunc(c.AuthUsers, func(u *user.User) bool { return u.Name == username && u.IsUser() && u.Provisioned }) {
			return nil, errors.New("oidc-users must map each unique subject to a provisioned, non-admin user")
		}
		login.users[subject] = username
		if c.OIDCDisablePasswordLogin {
			login.passwordDisabled[username] = struct{}{}
		}
	}
	return login, nil
}

func oidcHTTPS(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && u.Fragment == ""
}

func (l *oidcLogin) reserve(key string, ip netip.Addr) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	count := 0
	for k, attempt := range l.pending {
		if !attempt.expires.After(now) {
			delete(l.pending, k)
		} else if attempt.ip == ip {
			count++
		}
	}
	if count >= 8 || len(l.pending) >= 1024 {
		return false
	}
	l.pending[key] = oidcAttempt{ip: ip, expires: now.Add(oidcLifetime)}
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
		l.pending[next] = oidcAttempt{ip: a.ip, expires: time.Now().Add(time.Minute)}
	}
	return a, true
}

func oidcCookie(w http.ResponseWriter, name, value string, seconds int) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: seconds})
}

func (s *Server) handleOIDC(w http.ResponseWriter, r *http.Request) {
	// Keep codes, cookies and provider errors out of request tracing and API error logs.
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	l := s.oidc
	if l == nil {
		http.NotFound(w, r)
		return
	}
	if "https://"+r.Host != l.origin || r.URL.EscapedPath() != r.URL.Path {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	ip := extractIPAddress(r, s.config.BehindProxy, s.config.ProxyForwardedHeader, s.config.ProxyTrustedPrefixes)
	v := s.visitor(ip, nil)
	if !v.RequestAllowed().OK || !v.AuthAllowed().OK {
		w.WriteHeader(http.StatusTooManyRequests)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	client := &http.Client{
		Timeout:       10 * time.Second,
		Transport:     oidcTransport{},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	ctx = oidc.ClientContext(ctx, client)
	switch {
	case r.Method == http.MethodGet && r.URL.Path == oidcStart && r.URL.RawQuery == "":
		state := rand.Text()
		if !l.reserve(state, ip) {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		if l.start(ctx, w, state) {
			return
		}
		l.release(state)
	case r.Method == http.MethodGet && r.URL.Path == oidcCallback:
		if l.callback(ctx, w, r) {
			return
		}
	case r.Method == http.MethodPost && r.URL.Path == oidcFinish && r.URL.RawQuery == "" && r.Header.Get("Origin") == l.origin:
		ticket := r.Header.Get("X-OIDC-Login")
		cookie, err := r.Cookie(oidcTicket + ticket)
		if err == nil {
			a, ok := l.claim(ticket, cookie.Value, "")
			if ok && a.username != "" {
				oidcCookie(w, oidcTicket+ticket, "", -1)
				u, err := s.userManager.User(a.username)
				if err == nil && u.Provisioned && u.IsUser() && !u.Deleted {
					if err := s.issueLogin(w, u, v); err == nil {
						return
					}
				}
			}
		}
	}
	v.AuthFailed()
	w.WriteHeader(http.StatusBadRequest)
}

// Discovery and JWKS are read into memory by go-oidc. Reject oversized responses
// even when the provider uses chunked transfer encoding.
type oidcTransport struct{}

func (oidcTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	response, err := http.DefaultTransport.RoundTrip(r)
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

func (l *oidcLogin) start(ctx context.Context, w http.ResponseWriter, state string) bool {
	provider, err := oidc.NewProvider(ctx, l.issuer)
	if err != nil {
		return false
	}
	var metadata struct {
		Methods []string `json:"code_challenge_methods_supported"`
		Keys    string   `json:"jwks_uri"`
		Auth    []string `json:"token_endpoint_auth_methods_supported"`
	}
	endpoint := provider.Endpoint()
	if provider.Claims(&metadata) != nil || !slices.Contains(metadata.Methods, "S256") || !oidcHTTPS(metadata.Keys) || !oidcHTTPS(endpoint.AuthURL) || !oidcHTTPS(endpoint.TokenURL) {
		return false
	}
	endpoint.AuthStyle = oauth2.AuthStyleInHeader
	if len(metadata.Auth) > 0 && !slices.Contains(metadata.Auth, "client_secret_basic") {
		if !slices.Contains(metadata.Auth, "client_secret_post") {
			return false
		}
		endpoint.AuthStyle = oauth2.AuthStyleInParams
	}
	client := l.client
	client.Endpoint = endpoint
	a := oidcAttempt{expires: time.Now().Add(oidcLifetime), browser: rand.Text(), nonce: rand.Text(), verifier: oauth2.GenerateVerifier(), provider: provider, authStyle: endpoint.AuthStyle}
	l.mu.Lock()
	a.ip = l.pending[state].ip
	l.pending[state] = a
	l.mu.Unlock()
	oidcCookie(w, "__Host-ntfy-oidc-"+state, a.browser, int(oidcLifetime.Seconds()))
	w.Header().Set("Location", client.AuthCodeURL(state, oidc.Nonce(a.nonce), oauth2.S256ChallengeOption(a.verifier)))
	w.WriteHeader(http.StatusFound)
	return true
}

func (l *oidcLogin) callback(ctx context.Context, w http.ResponseWriter, r *http.Request) bool {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || q.Get("state") == "" || q.Has("auth") {
		return false
	}
	for _, values := range q {
		if len(values) != 1 {
			return false
		}
	}
	name := "__Host-ntfy-oidc-" + q.Get("state")
	cookie, err := r.Cookie(name)
	if err != nil {
		return false
	}
	ticket := rand.Text()
	a, ok := l.claim(q.Get("state"), cookie.Value, ticket)
	if !ok || a.provider == nil {
		return false
	}
	completed := false
	defer func() {
		if !completed {
			l.release(ticket)
		}
	}()
	oidcCookie(w, name, "", -1)
	if q.Has("error") || q.Get("code") == "" || (q.Has("iss") && q.Get("iss") != l.issuer) {
		return false
	}
	client := l.client
	client.Endpoint = a.provider.Endpoint()
	client.Endpoint.AuthStyle = a.authStyle
	token, err := client.Exchange(ctx, q.Get("code"), oauth2.VerifierOption(a.verifier))
	if err != nil {
		return false
	}
	raw, ok := token.Extra("id_token").(string)
	if !ok {
		return false
	}
	verifier := a.provider.Verifier(&oidc.Config{ClientID: client.ClientID, SupportedSigningAlgs: []string{"RS256", "ES256", "PS256", "EdDSA"}})
	id, err := verifier.Verify(ctx, raw)
	now := time.Now()
	if err != nil || id.Issuer != l.issuer || id.Nonce != a.nonce || id.IssuedAt.IsZero() || id.IssuedAt.After(now.Add(time.Minute)) || id.IssuedAt.Before(now.Add(-oidcLifetime)) || !id.Expiry.After(now) {
		return false
	}
	var claims map[string]json.RawMessage
	if id.Claims(&claims) != nil || len(id.Audience) != 1 {
		return false
	}
	// JWT claim names are case-sensitive. Reject aliases that Go's JSON
	// decoder could have folded onto a field used by go-oidc.
	for name := range claims {
		for _, standard := range []string{"iss", "sub", "aud", "exp", "iat", "nbf", "nonce", "at_hash"} {
			if name != standard && strings.EqualFold(name, standard) {
				return false
			}
		}
	}
	if id.AccessTokenHash != "" && id.VerifyAccessToken(token.AccessToken) != nil {
		return false
	}
	if raw, present := claims["azp"]; present {
		var party string
		if json.Unmarshal(raw, &party) != nil || party != client.ClientID {
			return false
		}
	}
	username := l.users[id.Subject]
	if username == "" {
		return false
	}
	browser := rand.Text()
	l.mu.Lock()
	l.pending[ticket] = oidcAttempt{ip: a.ip, expires: time.Now().Add(time.Minute), username: username, browser: browser}
	l.mu.Unlock()
	completed = true
	oidcCookie(w, oidcTicket+ticket, browser, 60)
	w.Header().Set("Location", "/login?oidc="+ticket)
	w.WriteHeader(http.StatusSeeOther)
	return true
}
