package server

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
	"heckel.io/ntfy/v2/user"
	"heckel.io/ntfy/v2/util"
)

func TestAccount_OIDCDisabled(t *testing.T) {
	s := newTestServer(t, newTestConfigWithAuthFile(t, ""))
	require.Contains(t, request(t, s, "GET", "/v1/config", "", nil).Body.String(), `"enable_oidc":false`)
	for _, path := range []string{"start", "callback", "finish"} {
		method := http.MethodGet
		if path == "finish" {
			method = http.MethodPost
		}
		rr := request(t, s, method, "/v1/account/oidc/"+path, "", nil)
		require.Equal(t, http.StatusNotFound, rr.Code)
		require.Equal(t, "application/json", rr.Header().Get("Content-Type"))
		require.Contains(t, rr.Body.String(), `"code":40401`)
	}
}

func TestAccount_OIDCInvalidConfig(t *testing.T) {
	conf := NewConfig()
	conf.EnableLogin = true
	conf.BaseURL = "https://ntfy.example"
	conf.OIDCIssuer = "https://id.example"
	conf.OIDCClientID = "ntfy"
	_, err := New(conf)
	require.ErrorContains(t, err, "oidc-client-secret")
}

func TestAccount_OIDC(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, nil)
	require.NoError(t, err)
	var issuer, nonce, challenge string
	mux := http.NewServeMux()
	idp := httptest.NewTLSServer(mux)
	defer idp.Close()
	issuer = idp.URL
	var discoveries atomic.Int32
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		if discoveries.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"issuer": issuer, "authorization_endpoint": issuer + "/authorize", "token_endpoint": issuer + "/token", "jwks_uri": issuer + "/keys", "code_challenge_methods_supported": []string{"S256"}})
	})
	mux.HandleFunc("/keys", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey}}})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		client, secret, ok := r.BasicAuth()
		digest := sha256.Sum256([]byte(r.FormValue("code_verifier")))
		if !ok || client != "ntfy" || secret != "test-secret" || r.FormValue("redirect_uri") != "https://ntfy.example/v1/account/oidc/callback" || base64.RawURLEncoding.EncodeToString(digest[:]) != challenge {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		now := time.Now()
		claims := map[string]any{"iss": issuer, "sub": "subject", "aud": "ntfy", "iat": now.Unix(), "exp": now.Add(time.Minute).Unix(), "nonce": nonce}
		code := r.FormValue("code")
		accessToken := "provider-token"
		hash := sha256.Sum256([]byte(accessToken))
		accessTokenHash := base64.RawURLEncoding.EncodeToString(hash[:sha256.Size/2])
		switch code {
		case "unavailable":
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		case "example":
			claims["at_hash"] = accessTokenHash
		case "uppercase-azp":
			claims["AZP"] = "unrelated claim"
		case "uppercase-iss", "uppercase-sub", "uppercase-aud", "uppercase-exp", "uppercase-iat", "uppercase-nonce":
			name := strings.TrimPrefix(code, "uppercase-")
			claims[strings.ToUpper(name)] = claims[name]
			delete(claims, name)
		case "uppercase-nbf":
			claims["NBF"] = now.Unix()
		case "uppercase-at-hash":
			claims["AT_HASH"] = accessTokenHash
		case "conflicting-case":
			claims["SUB"] = "unassigned"
		case "wrong-at-hash":
			claims["at_hash"] = "mismatch"
		case "wrong-issuer":
			claims["iss"] = "https://other.example"
		case "wrong-audience":
			claims["aud"] = "other"
		case "extra-audience":
			claims["aud"] = []string{"ntfy", "other"}
			claims["azp"] = "ntfy"
		case "null-party":
			claims["azp"] = nil
		case "empty-party":
			claims["azp"] = ""
		case "wrong-party":
			claims["azp"] = "other"
		case "wrong-multi-party":
			claims["aud"] = []string{"ntfy", "other"}
			claims["azp"] = "other"
		case "missing-party":
			claims["aud"] = []string{"ntfy", "other"}
		case "expired":
			claims["exp"] = now.Add(-time.Minute).Unix()
		case "future":
			claims["iat"] = now.Add(time.Hour).Unix()
		case "wrong-nonce":
			claims["nonce"] = "other"
		case "unknown":
			claims["sub"] = "unassigned"
			claims["email"] = "alice@example.com"
		}
		token, err := jwt.Signed(signer).Claims(claims).Serialize()
		if err != nil {
			w.WriteHeader(500)
			return
		}
		if r.FormValue("code") == "bad-signature" {
			token = token[:len(token)-8] + "abcdefgh"
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"access_token": accessToken, "token_type": "Bearer", "id_token": token})
	})
	conf := newTestConfigWithAuthFile(t, "")
	conf.BaseURL = "https://ntfy.example"
	conf.EnableLogin = true
	conf.OIDCIssuer = issuer
	conf.OIDCClientID = "ntfy"
	conf.OIDCClientSecret = "test-secret"
	conf.OIDCUsers = []string{"alice:subject"}
	conf.VisitorAuthFailureLimitBurst = 1
	conf.AuthDefault = user.PermissionDenyAll
	conf.AuthAccess = map[string][]*user.Grant{
		"alice": {{TopicPattern: "alerts", Permission: user.PermissionReadWrite}},
	}
	hash, err := bcrypt.GenerateFromPassword([]byte("password"), bcrypt.MinCost)
	require.NoError(t, err)
	conf.AuthUsers = []*user.User{{Name: "alice", Hash: string(hash), Role: user.RoleUser, Provisioned: true}}
	s := newTestServer(t, conf)
	s.oidc.transport = idp.Client().Transport
	require.Contains(t, request(t, s, "GET", "/v1/config", "", nil).Body.String(), `"enable_oidc":true`)
	basic := map[string]string{"Authorization": util.BasicAuth("alice", "password")}
	require.Equal(t, http.StatusOK, request(t, s, "POST", "/v1/account/login", "", basic).Code)
	device := request(t, s, "POST", "/v1/account/token", `{"label":"device"}`, basic)
	require.Equal(t, http.StatusOK, device.Code)
	var access apiAccountTokenResponse
	require.NoError(t, json.Unmarshal(device.Body.Bytes(), &access))
	for _, auth := range []string{basic["Authorization"], util.BearerAuth(access.Token), util.BasicAuth("", access.Token)} {
		headers := map[string]string{"Authorization": auth}
		require.Equal(t, http.StatusOK, request(t, s, "POST", "/alerts", "hello", headers).Code)
		require.Equal(t, http.StatusOK, request(t, s, "GET", "/alerts/sse?poll=1", "", headers).Code)
		require.Equal(t, http.StatusForbidden, request(t, s, "POST", "/other", "hello", headers).Code)
	}
	queryAuth := base64.RawURLEncoding.EncodeToString([]byte(basic["Authorization"]))
	require.Equal(t, http.StatusOK, request(t, s, "GET", "/alerts/sse?poll=1&auth="+queryAuth, "", nil).Code)
	begin := func() *httptest.ResponseRecorder {
		return request(t, s, "GET", conf.BaseURL+"/v1/account/oidc/start", "", nil)
	}
	failed := func(rr *httptest.ResponseRecorder) {
		t.Helper()
		require.Equal(t, http.StatusSeeOther, rr.Code)
		require.Equal(t, "/login?oidc_error=1", rr.Header().Get("Location"))
	}
	failed(begin())
	require.Equal(t, http.StatusOK, request(t, s, "POST", "/alerts", "hello", basic).Code)
	for _, query := range []string{"error=access_denied", "code=unavailable"} {
		attempt := begin()
		auth, err := url.Parse(attempt.Header().Get("Location"))
		require.NoError(t, err)
		nonce, challenge = auth.Query().Get("nonce"), auth.Query().Get("code_challenge")
		callback := conf.BaseURL + "/v1/account/oidc/callback?" + query + "&state=" + auth.Query().Get("state")
		failed(request(t, s, "GET", callback, "", nil, func(r *http.Request) { r.AddCookie(attempt.Result().Cookies()[0]) }))
		require.Equal(t, http.StatusOK, request(t, s, "POST", "/alerts", "hello", basic).Code)
	}
	for i := 1; i <= 9; i++ {
		rr := request(t, s, "GET", conf.BaseURL+"/v1/account/oidc/start", "", nil, func(r *http.Request) {
			r.RemoteAddr = fmt.Sprintf("[2001:db8::%d]:1234", i)
		})
		if i <= 8 {
			require.Equal(t, http.StatusFound, rr.Code)
		} else {
			require.Equal(t, http.StatusTooManyRequests, rr.Code)
			require.Contains(t, rr.Body.String(), `"code":42906`)
		}
	}
	require.Equal(t, int32(2), discoveries.Load())
	start := begin()
	require.Equal(t, 302, start.Code)
	target, err := url.Parse(start.Header().Get("Location"))
	require.NoError(t, err)
	require.Equal(t, issuer+"/authorize", target.Scheme+"://"+target.Host+target.Path)
	q := target.Query()
	require.Equal(t, "code", q.Get("response_type"))
	require.Equal(t, "openid", q.Get("scope"))
	require.Equal(t, "S256", q.Get("code_challenge_method"))
	nonce, challenge = q.Get("nonce"), q.Get("code_challenge")
	require.NotEmpty(t, nonce)
	require.NotEmpty(t, challenge)
	require.NotEmpty(t, q.Get("state"))
	callback := conf.BaseURL + "/v1/account/oidc/callback?code=example&state=" + url.QueryEscape(q.Get("state"))
	withCookie := func(cookie *http.Cookie) func(*http.Request) { return func(r *http.Request) { r.AddCookie(cookie) } }
	cookie := start.Result().Cookies()[0]
	require.True(t, cookie.Secure && cookie.HttpOnly)
	logs := captureLog(t, func() {
		failed(request(t, s, "GET", callback, "", nil, func(r *http.Request) { r.RequestURI = r.URL.RequestURI() }))
	})
	require.Contains(t, logs, "missing browser cookie")
	require.NotContains(t, logs, q.Get("state"))
	failed(request(t, s, "GET", callback+"&state=other", "", nil, withCookie(cookie)))
	failed(request(t, s, "GET", callback+"&code=other", "", nil, withCookie(cookie)))
	result := request(t, s, "GET", callback, "", nil, withCookie(cookie))
	require.Equal(t, 303, result.Code)
	landing, err := url.Parse(result.Header().Get("Location"))
	require.NoError(t, err)
	require.Equal(t, "/login", landing.Path)
	require.NotEmpty(t, landing.Query().Get("oidc"))
	failed(request(t, s, "GET", callback, "", nil, withCookie(cookie)))
	finish := conf.BaseURL + "/v1/account/oidc/finish"
	ticket := result.Result().Cookies()[1]
	headers := map[string]string{"Origin": conf.BaseURL, "X-OIDC-Login": landing.Query().Get("oidc")}
	other := begin()
	second, err := url.Parse(other.Header().Get("Location"))
	require.NoError(t, err)
	nonce, challenge = second.Query().Get("nonce"), second.Query().Get("code_challenge")
	secondCallback := conf.BaseURL + "/v1/account/oidc/callback?code=second&state=" + url.QueryEscape(second.Query().Get("state"))
	otherResult := request(t, s, "GET", secondCallback, "", nil, withCookie(other.Result().Cookies()[0]))
	require.Equal(t, 303, otherResult.Code)
	otherTicket := otherResult.Result().Cookies()[1]
	require.NotEqual(t, ticket.Name, otherTicket.Name)
	require.Equal(t, 400, request(t, s, "POST", finish, "", headers, withCookie(otherTicket)).Code)
	require.Equal(t, 400, request(t, s, "POST", finish, "", nil, withCookie(ticket)).Code)
	var session *httptest.ResponseRecorder
	logs = captureLog(t, func() {
		session = request(t, s, "POST", finish, "", headers, withCookie(ticket))
	})
	require.Contains(t, logs, "Logging in user alice")
	require.NotContains(t, logs, ticket.Value)
	require.NotContains(t, logs, headers["X-OIDC-Login"])
	require.Equal(t, 200, session.Code)
	replay := request(t, s, "POST", finish, "", headers, withCookie(ticket))
	require.Equal(t, http.StatusBadRequest, replay.Code)
	require.Contains(t, replay.Body.String(), `"code":40000`)
	var login apiAccountLoginResponse
	require.NoError(t, json.Unmarshal(session.Body.Bytes(), &login))
	require.Equal(t, "alice", login.Username)
	require.True(t, user.ValidToken(login.Token))
	for _, suffix := range []string{"&iss=https://other.example", "&error=access_denied"} {
		attempt := begin()
		auth, err := url.Parse(attempt.Header().Get("Location"))
		require.NoError(t, err)
		callback := conf.BaseURL + "/v1/account/oidc/callback?code=example&state=" + url.QueryEscape(auth.Query().Get("state"))
		withBrowser := withCookie(attempt.Result().Cookies()[0])
		failed(request(t, s, "GET", callback+suffix, "", nil, withBrowser))
		failed(request(t, s, "GET", callback, "", nil, withBrowser))
	}
	for i, code := range []string{"wrong-issuer", "wrong-audience", "extra-audience", "null-party", "empty-party", "wrong-party", "wrong-multi-party", "missing-party", "expired", "future", "wrong-nonce", "unknown", "bad-signature",
		"uppercase-iss", "uppercase-sub", "uppercase-aud", "uppercase-exp", "uppercase-iat", "uppercase-nonce",
		"uppercase-nbf", "uppercase-at-hash", "conflicting-case", "wrong-at-hash", "uppercase-azp",
	} {
		t.Run(code, func(t *testing.T) {
			// Give each case its own browser and rate-limit bucket.
			fromClient := func(r *http.Request) {
				r.RemoteAddr = fmt.Sprintf("192.0.2.%d:1234", i+2)
			}
			attempt := request(t, s, "GET", conf.BaseURL+"/v1/account/oidc/start", "", nil, fromClient)
			require.Equal(t, 302, attempt.Code)
			auth, err := url.Parse(attempt.Header().Get("Location"))
			require.NoError(t, err)
			values := auth.Query()
			nonce, challenge = values.Get("nonce"), values.Get("code_challenge")
			callback := conf.BaseURL + "/v1/account/oidc/callback?code=" + code + "&state=" + url.QueryEscape(values.Get("state"))
			rr := request(t, s, "GET", callback, "", nil, fromClient, withCookie(attempt.Result().Cookies()[0]))
			if code == "uppercase-azp" {
				require.Equal(t, http.StatusSeeOther, rr.Code)
				target, err := url.Parse(rr.Header().Get("Location"))
				require.NoError(t, err)
				require.NotEmpty(t, target.Query().Get("oidc"))
				require.False(t, target.Query().Has("oidc_error"))
			} else {
				failed(rr)
			}
		})
	}

	sessionAuth := map[string]string{"Authorization": util.BearerAuth(login.Token)}
	require.Equal(t, "alice", getAccount(t, s, sessionAuth).Username)
	require.Equal(t, http.StatusOK, request(t, s, "POST", "/alerts", "from OIDC", sessionAuth).Code)
	sse := request(t, s, "GET", "/alerts/sse?poll=1&since=all", "", sessionAuth)
	require.Equal(t, http.StatusOK, sse.Code)
	require.Contains(t, sse.Body.String(), "from OIDC")
	require.Equal(t, http.StatusForbidden, request(t, s, "GET", "/other/sse?poll=1", "", sessionAuth).Code)
	require.Equal(t, http.StatusOK, request(t, s, "DELETE", "/v1/account/token", "", sessionAuth).Code)
	require.Equal(t, http.StatusUnauthorized, request(t, s, "POST", "/alerts", "after logout", sessionAuth).Code)
}
