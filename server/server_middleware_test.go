package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"heckel.io/ntfy/v2/user"
	"heckel.io/ntfy/v2/util"
)

func TestServer_EnsureUser_AnonymousNotAuthorizedAsConcurrentUser(t *testing.T) {
	// An anonymous request that overlaps with an authenticated request from the same IP must not
	// see that request's user, or it could mint a token for the victim's account (#1051)
	c := newTestConfigWithAuthFile(t, "")
	c.AuthDefault = user.PermissionDenyAll
	s := newTestServer(t, c)
	require.Nil(t, s.userManager.AddUser("phil", "phil12345", user.RoleUser, false, false))
	u, err := s.userManager.User("phil")
	require.Nil(t, err)
	ip := netip.MustParseAddr("9.9.9.9")

	anon := s.visitor(ip, nil)
	s.visitor(ip, u) // The concurrent authenticated request, made deterministic

	nextCalled := false
	next := func(w http.ResponseWriter, r *http.Request, v *visitor) error {
		nextCalled = true
		return nil
	}
	r, _ := http.NewRequest("POST", "/v1/account/token", nil)
	err = s.ensureUser(next)(httptest.NewRecorder(), r, anon)
	require.Equal(t, errHTTPUnauthorized, err)
	require.False(t, nextCalled)
}

func TestServer_AuthorizeTopic_UserSurvivesConcurrentAnonymousRequest(t *testing.T) {
	// The reverse direction: an authenticated request must not be authorized as nobody (and be
	// rejected under deny-all) because an anonymous request from the same IP overlapped with it
	// (#1051, #2113)
	c := newTestConfigWithAuthFile(t, "")
	c.AuthDefault = user.PermissionDenyAll
	s := newTestServer(t, c)
	require.Nil(t, s.userManager.AddUser("phil", "phil12345", user.RoleUser, false, false))
	require.Nil(t, s.userManager.AllowAccess("phil", "mytopic", user.PermissionReadWrite))
	u, err := s.userManager.User("phil")
	require.Nil(t, err)
	ip := netip.MustParseAddr("9.9.9.9")

	authed := s.visitor(ip, u)
	s.visitor(ip, nil) // The concurrent anonymous request, made deterministic

	nextCalled := false
	next := func(w http.ResponseWriter, r *http.Request, v *visitor) error {
		nextCalled = true
		return nil
	}
	r, _ := http.NewRequest("PUT", "/mytopic", nil)
	require.Nil(t, s.authorizeTopicWrite(next)(httptest.NewRecorder(), r, authed))
	require.True(t, nextCalled)
}

func TestServer_AuthorizeTopic_TermsOverdue(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		s := newTestServerWithTerms(t, databaseURL, -time.Hour)
		require.Nil(t, s.userManager.AddUser("phil", "phil", user.RoleUser, false, false))
		phil := map[string]string{"Authorization": util.BasicAuth("phil", "phil")}
		token := createTestToken(t, s, "phil")

		requests := [][]string{
			{"PUT", "/mytopic", "hi"},
			{"POST", "/", `{"topic":"mytopic", "message":"hi"}`},
			{"GET", "/mytopic/publish?message=hi", ""},
			{"DELETE", "/mytopic/some-id", ""},
			{"PUT", "/mytopic/some-id/clear", ""},
			{"GET", "/mytopic/json?poll=1", ""},
			{"GET", "/mytopic/sse?poll=1", ""},
			{"GET", "/mytopic/raw?poll=1", ""},
			{"GET", "/mytopic/ws", ""},
			{"GET", "/mytopic/auth", ""},
		}
		for _, r := range requests {
			for _, headers := range []map[string]string{phil, {"Authorization": util.BearerAuth(token)}} {
				rr := request(t, s, r[0], r[1], r[2], headers)
				require.Equal(t, 403, rr.Code, r)
				httpErr := toHTTPError(t, rr.Body.String())
				require.Equal(t, 40303, httpErr.Code, r)
				require.Contains(t, httpErr.Message, testTermsURL)
			}
		}

		// The account stays usable, and accepting the terms gives access again
		rr := request(t, s, "GET", "/v1/account", "", phil)
		require.Equal(t, 200, rr.Code)
		rr = request(t, s, "POST", "/v1/account/terms", "", phil)
		require.Equal(t, 200, rr.Code)
		rr = request(t, s, "PUT", "/mytopic", "hi", phil)
		require.Equal(t, 200, rr.Code)
		rr = request(t, s, "GET", "/mytopic/json?poll=1", "", phil)
		require.Equal(t, 200, rr.Code)
	})
}

func TestServer_AuthorizeTopic_TermsChangedSinceAccepted(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		conf := newTestConfigWithAuthFile(t, databaseURL)
		configureTestTerms(conf, -time.Hour)
		s := newTestServer(t, conf)
		require.Nil(t, s.userManager.AddUser("phil", "phil", user.RoleUser, false, true))
		phil := map[string]string{"Authorization": util.BasicAuth("phil", "phil")}
		rr := request(t, s, "PUT", "/mytopic", "hi", phil)
		require.Equal(t, 200, rr.Code)

		// The server restarts with terms that changed after they accepted
		conf.TermsLastUpdated = time.Now().Add(time.Minute)
		s2 := newTestServer(t, conf)
		rr = request(t, s2, "PUT", "/mytopic", "hi", phil)
		require.Equal(t, 403, rr.Code)
		require.Equal(t, 40303, toHTTPError(t, rr.Body.String()).Code)
	})
}

func TestServer_AuthorizeTopic_TermsOverdue_Exempt(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		s := newTestServerWithTerms(t, databaseURL, -time.Hour)
		require.Nil(t, s.userManager.AddUser("admin", "admin", user.RoleAdmin, false, false))

		// Admins are exempt, and the server cannot know what anonymous users accepted
		rr := request(t, s, "PUT", "/mytopic", "hi", map[string]string{"Authorization": util.BasicAuth("admin", "admin")})
		require.Equal(t, 200, rr.Code)
		rr = request(t, s, "PUT", "/mytopic", "hi", nil)
		require.Equal(t, 200, rr.Code)
	})
}

func TestServer_AuthorizeTopic_TermsNotEnforced(t *testing.T) {
	tests := map[string]func(conf *Config){
		"before the deadline": func(conf *Config) { conf.TermsAcceptDeadline = time.Now().Add(time.Hour) },
		"without a deadline":  func(conf *Config) { conf.TermsAcceptDeadline = time.Time{} },
		"not configured":      func(conf *Config) { conf.TermsLastUpdated, conf.TermsAcceptDeadline = time.Time{}, time.Time{} },
	}
	for name, configure := range tests {
		t.Run(name, func(t *testing.T) {
			forEachBackend(t, func(t *testing.T, databaseURL string) {
				conf := newTestConfigWithAuthFile(t, databaseURL)
				configureTestTerms(conf, -time.Hour)
				configure(conf)
				s := newTestServer(t, conf)
				require.Nil(t, s.userManager.AddUser("phil", "phil", user.RoleUser, false, false))
				phil := map[string]string{"Authorization": util.BasicAuth("phil", "phil")}
				rr := request(t, s, "PUT", "/mytopic", "hi", phil)
				require.Equal(t, 200, rr.Code)
				rr = request(t, s, "GET", "/mytopic/json?poll=1", "", phil)
				require.Equal(t, 200, rr.Code)
				rr = request(t, s, "POST", "/v1/account/subscription", `{"base_url":"http://127.0.0.1:12345", "topic":"mytopic"}`, phil)
				require.Equal(t, 200, rr.Code)
			})
		})
	}
}

func TestServer_EnsureTermsAccepted_AccountTopics(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		conf := newTestConfigWithAuthFile(t, databaseURL)
		conf.EnableReservations = true
		configureTestTerms(conf, -time.Hour)
		s := newTestServer(t, conf)
		require.Nil(t, s.userManager.AddTier(&user.Tier{Code: "pro", ReservationLimit: 5, MessageLimit: 100, MessageExpiryDuration: time.Hour}))
		require.Nil(t, s.userManager.AddUser("admin", "admin", user.RoleAdmin, false, false))
		require.Nil(t, s.userManager.AddUser("phil", "phil", user.RoleUser, false, false))
		require.Nil(t, s.userManager.ChangeTier("phil", "pro"))
		admin := map[string]string{"Authorization": util.BasicAuth("admin", "admin")}
		phil := map[string]string{"Authorization": util.BasicAuth("phil", "phil")}

		// Before the deadline, they reserved a private topic with a message, and subscribed to it
		require.Nil(t, s.userManager.AddReservation("phil", "secret", user.PermissionDenyAll, 5))
		require.Nil(t, s.userManager.ChangeSettings(testUserID(t, s, "phil"), &user.Prefs{
			Subscriptions: []*user.Subscription{{BaseURL: conf.BaseURL, Topic: "secret"}},
		}))
		rr := request(t, s, "PUT", "/secret", "private message", admin)
		require.Equal(t, 200, rr.Code)

		requests := []struct {
			method, path, body string
			headers            map[string]string
		}{
			{"POST", "/v1/account/reservation", `{"topic":"secret", "everyone":"read-write"}`, nil}, // Open it to everyone, to use it anonymously
			{"POST", "/v1/account/reservation", `{"topic":"other", "everyone":"deny-all"}`, nil},
			{"PATCH", "/v1/account/subscription", `{"base_url":"` + conf.BaseURL + `", "topic":"secret", "display_name":"Renamed"}`, nil},
			{"POST", "/v1/account/subscription", `{"base_url":"` + conf.BaseURL + `", "topic":"other"}`, nil},
			{"DELETE", "/v1/account/subscription", "", map[string]string{"X-BaseURL": conf.BaseURL, "X-Topic": "secret"}},
			{"DELETE", "/v1/account/reservation/secret", "", map[string]string{"X-Delete-Messages": "true"}}, // Last: all of them work once accepted
		}
		send := func(i int) *httptest.ResponseRecorder {
			headers := map[string]string{"Authorization": phil["Authorization"]}
			for k, v := range requests[i].headers {
				headers[k] = v
			}
			return request(t, s, requests[i].method, requests[i].path, requests[i].body, headers)
		}
		for i, r := range requests {
			rr := send(i)
			require.Equal(t, 403, rr.Code, r)
			httpErr := toHTTPError(t, rr.Body.String())
			require.Equal(t, 40303, httpErr.Code, r)
			require.Contains(t, httpErr.Message, testTermsURL)
		}

		// Nothing changed: the topic is still theirs, private, and has its message
		rr = request(t, s, "GET", "/v1/account", "", phil)
		require.Equal(t, 200, rr.Code)
		var account apiAccountResponse
		require.Nil(t, json.NewDecoder(rr.Body).Decode(&account))
		require.Len(t, account.Reservations, 1)
		require.Equal(t, "secret", account.Reservations[0].Topic)
		require.Equal(t, "deny-all", account.Reservations[0].Everyone)
		require.Len(t, account.Subscriptions, 1)
		require.Equal(t, "secret", account.Subscriptions[0].Topic)
		require.Nil(t, account.Subscriptions[0].DisplayName)
		rr = request(t, s, "GET", "/secret/json?poll=1", "", nil)
		require.Equal(t, 403, rr.Code)
		rr = request(t, s, "GET", "/secret/json?poll=1", "", admin)
		require.Len(t, toMessages(t, rr.Body.String()), 1)

		// Admins are exempt
		rr = request(t, s, "POST", "/v1/account/reservation", `{"topic":"admintopic", "everyone":"deny-all"}`, admin)
		require.Equal(t, 200, rr.Code)
		rr = request(t, s, "POST", "/v1/account/subscription", `{"base_url":"`+conf.BaseURL+`", "topic":"admintopic"}`, admin)
		require.Equal(t, 200, rr.Code)

		// Accepting the terms gives access again
		rr = request(t, s, "POST", "/v1/account/terms", "", phil)
		require.Equal(t, 200, rr.Code)
		for i, r := range requests {
			require.Equal(t, 200, send(i).Code, r)
		}
	})
}

func createTestToken(t *testing.T, s *Server, username string) string {
	token, err := s.userManager.CreateToken(testUserID(t, s, username), "", time.Now().Add(time.Hour), netip.IPv4Unspecified(), false)
	require.Nil(t, err)
	return token.Value
}
