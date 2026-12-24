package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"heckel.io/ntfy/v2/device"
	"heckel.io/ntfy/v2/user"
	"heckel.io/ntfy/v2/util"
)

const testTermsURL = "https://ntfy.sh/docs/terms/"

func TestTerms_Overdue_NoAccessToTopics(t *testing.T) {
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

func TestTerms_NewVersion(t *testing.T) {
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

func TestTerms_Overdue_Exempt(t *testing.T) {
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

func TestTerms_NotEnforced(t *testing.T) {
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
			})
		})
	}
}

func TestTerms_Accept(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		s := newTestServerWithTerms(t, databaseURL, time.Hour)
		require.Nil(t, s.userManager.AddUser("phil", "phil", user.RoleUser, false, false))
		phil := map[string]string{"Authorization": util.BasicAuth("phil", "phil")}
		termsAccepted := func() int64 {
			rr := request(t, s, "GET", "/v1/account", "", phil)
			require.Equal(t, 200, rr.Code)
			var account apiAccountResponse
			require.Nil(t, json.NewDecoder(rr.Body).Decode(&account))
			return account.TermsAccepted
		}
		require.Equal(t, int64(0), termsAccepted())

		rr := request(t, s, "POST", "/v1/account/terms", "", nil)
		require.Equal(t, 401, rr.Code)
		require.Equal(t, int64(0), termsAccepted())

		before := time.Now().Unix()
		rr = request(t, s, "POST", "/v1/account/terms", "", phil)
		require.Equal(t, 200, rr.Code)
		require.GreaterOrEqual(t, termsAccepted(), before)
		require.LessOrEqual(t, termsAccepted(), time.Now().Unix())

		s.config.TermsURL = ""
		rr = request(t, s, "POST", "/v1/account/terms", "", phil)
		require.Equal(t, 404, rr.Code)
	})
}

func TestTerms_DeadlineEndsStreams(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		s := newTestServerWithTerms(t, databaseURL, 2*time.Second)
		require.Nil(t, s.userManager.AddUser("phil", "phil", user.RoleUser, false, false))
		require.Nil(t, s.userManager.AddUser("ben", "ben", user.RoleUser, false, true))
		httpServer := httptest.NewServer(http.HandlerFunc(s.handle))
		t.Cleanup(httpServer.Close) // Waits for open streams, so it must run after the cleanups below

		// Each function subscribes, and returns a channel that is closed when the server ends the stream
		subscribeWS := func(username string) chan struct{} {
			wsURL := "ws" + strings.TrimPrefix(httpServer.URL, "http") + "/mytopic/ws"
			conn, _, err := websocket.DefaultDialer.Dial(wsURL, http.Header{"Authorization": {util.BasicAuth(username, username)}})
			require.Nil(t, err)
			t.Cleanup(func() { conn.Close() })
			done := make(chan struct{})
			go func() {
				defer close(done)
				for {
					if _, _, err := conn.ReadMessage(); err != nil {
						return
					}
				}
			}()
			return done
		}
		subscribeJSON := func(username string) chan struct{} {
			req, err := http.NewRequest("GET", httpServer.URL+"/mytopic/json", nil)
			require.Nil(t, err)
			req.Header.Set("Authorization", util.BasicAuth(username, username))
			resp, err := http.DefaultClient.Do(req)
			require.Nil(t, err)
			require.Equal(t, 200, resp.StatusCode)
			t.Cleanup(func() { resp.Body.Close() })
			done := make(chan struct{})
			go func() {
				defer close(done)
				buf := make([]byte, 1024)
				for {
					if _, err := resp.Body.Read(buf); err != nil {
						return
					}
				}
			}()
			return done
		}
		overdue := []chan struct{}{subscribeWS("phil"), subscribeJSON("phil")}
		accepted := []chan struct{}{subscribeWS("ben"), subscribeJSON("ben")}
		for _, done := range append(overdue, accepted...) {
			select {
			case <-done:
				t.Fatal("stream ended before the deadline")
			default:
			}
		}
		for _, done := range overdue {
			select {
			case <-done:
				require.False(t, time.Now().Before(s.config.TermsAcceptDeadline))
			case <-time.After(10 * time.Second):
				t.Fatal("stream did not end at the deadline")
			}
		}
		time.Sleep(200 * time.Millisecond)
		for _, done := range accepted {
			select {
			case <-done:
				t.Fatal("stream of a user who accepted the terms ended")
			default:
			}
		}
	})
}

func TestTerms_Overdue_DeviceRegistration(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		conf := newTestConfigWithAuthFile(t, databaseURL)
		configureTestTerms(conf, -time.Hour)
		s := newTestServerWithDevices(t, conf)
		require.Nil(t, s.userManager.AddUser("phil", "phil", user.RoleUser, false, false))
		phil := map[string]string{"Authorization": util.BasicAuth("phil", "phil")}
		body := `{"fid":"fid-phil", "platform":"ios", "version":"1.0", "delivery":"device", "topics":[{"topic":"mytopic"}]}`

		registerTestDevice(t, s, "fid-phil", testUserID(t, s, "phil"), device.DeliveryDevice, "mytopic", "other")
		requireTopics := func(topics map[string]int) {
			for topic, count := range topics {
				targets, err := s.devices.TargetsForTopic(context.Background(), topic)
				require.Nil(t, err)
				require.Len(t, targets, count, topic)
			}
		}

		// The request fails as a whole, so the device keeps the topics it registered before
		rr := request(t, s, "POST", "/v1/devices", body, phil)
		require.Equal(t, 403, rr.Code)
		require.Equal(t, 40303, toHTTPError(t, rr.Body.String()).Code)
		requireTopics(map[string]int{"mytopic": 1, "other": 1})

		rr = request(t, s, "POST", "/v1/account/terms", "", phil)
		require.Equal(t, 200, rr.Code)
		rr = request(t, s, "POST", "/v1/devices", body, phil)
		require.Equal(t, 200, rr.Code, rr.Body.String())
		requireTopics(map[string]int{"mytopic": 1, "other": 0})
	})
}

func TestTerms_Overdue_NoDeviceSends(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		conf := newTestConfigWithAuthFile(t, databaseURL)
		configureTestTerms(conf, -time.Hour)
		s, sender := newTestServerWithFirebaseService(t, conf)
		require.Nil(t, s.userManager.AddUser("phil", "phil", user.RoleUser, false, false))
		require.Nil(t, s.userManager.AddUser("ben", "ben", user.RoleUser, false, true))
		registerTestDevice(t, s, "ios-phil", testUserID(t, s, "phil"), device.DeliveryDevice, "mytopic")
		registerTestDevice(t, s, "ios-ben", testUserID(t, s, "ben"), device.DeliveryDevice, "mytopic")

		rr := request(t, s, "PUT", "/mytopic", "hi", nil)
		require.Equal(t, 200, rr.Code)
		waitFor(t, func() bool {
			return len(sender.FIDs()) >= 1
		})
		time.Sleep(100 * time.Millisecond)
		require.Equal(t, []string{"ios-ben"}, sender.FIDs())

		// The registration survives, so sends resume once they accept
		require.Nil(t, s.userManager.AcceptTerms(testUserID(t, s, "phil")))
		rr = request(t, s, "PUT", "/mytopic", "hi again", nil)
		require.Equal(t, 200, rr.Code)
		waitFor(t, func() bool {
			return len(sender.FIDs()) == 3
		})
		require.Contains(t, sender.FIDs(), "ios-phil")
	})
}

func newTestServerWithTerms(t *testing.T, databaseURL string, deadline time.Duration) *Server {
	conf := newTestConfigWithAuthFile(t, databaseURL)
	configureTestTerms(conf, deadline)
	return newTestServer(t, conf)
}

// configureTestTerms sets terms that changed a day ago, and must be accepted by the deadline from now
func configureTestTerms(conf *Config, deadline time.Duration) {
	conf.TermsURL = testTermsURL
	conf.TermsLastUpdated = time.Now().Add(-24 * time.Hour)
	conf.TermsAcceptDeadline = time.Now().Add(deadline)
}

func createTestToken(t *testing.T, s *Server, username string) string {
	token, err := s.userManager.CreateToken(testUserID(t, s, username), "", time.Now().Add(time.Hour), netip.IPv4Unspecified(), false)
	require.Nil(t, err)
	return token.Value
}
