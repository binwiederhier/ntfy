//go:build !nowebpush

package server

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/SherClockHolmes/webpush-go"
	"github.com/stretchr/testify/require"
	"heckel.io/ntfy/v2/model"
	"heckel.io/ntfy/v2/user"
	"heckel.io/ntfy/v2/util"
	wpush "heckel.io/ntfy/v2/webpush"
)

const (
	testWebPushEndpoint = "https://updates.push.services.mozilla.com/wpush/v1/AAABBCCCDDEEEFFF"
	testWebPushAuth     = "kSC3T8aN1JCQxxPdrFLrZg"
	testWebPushP256dh   = "BMKKbxdUU_xLS7G1Wh5AN8PvWOjCzkCuKZYb8apcqYrDxjOF_2piggBnoJLQYx9IeSD70fNuwawI3e9Y8m3S3PE"
)

func TestServer_WebPush_Enabled(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		conf := newTestConfig(t, databaseURL)
		conf.WebRoot = "" // Disable web app
		s := newTestServer(t, conf)

		rr := request(t, s, "GET", "/manifest.webmanifest", "", nil)
		require.Equal(t, 404, rr.Code)

		conf2 := newTestConfig(t, databaseURL)
		s2 := newTestServer(t, conf2)

		rr = request(t, s2, "GET", "/manifest.webmanifest", "", nil)
		require.Equal(t, 404, rr.Code)

		conf3 := newTestConfigWithWebPush(t, databaseURL)
		s3 := newTestServer(t, conf3)

		rr = request(t, s3, "GET", "/manifest.webmanifest", "", nil)
		require.Equal(t, 200, rr.Code)
		require.Equal(t, "application/manifest+json", rr.Header().Get("Content-Type"))

	})
}
func TestServer_WebPush_Disabled(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		s := newTestServer(t, newTestConfig(t, databaseURL))

		response := request(t, s, "POST", "/v1/webpush", payloadForTopics(t, []string{"test-topic"}, testWebPushEndpoint), nil)
		require.Equal(t, 404, response.Code)
	})
}

func TestServer_WebPush_TopicAdd(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		s := newTestServer(t, newTestConfigWithWebPush(t, databaseURL))

		response := request(t, s, "POST", "/v1/webpush", payloadForTopics(t, []string{"test-topic"}, testWebPushEndpoint), nil)
		require.Equal(t, 200, response.Code)
		require.Equal(t, `{"success":true}`+"\n", response.Body.String())

		subs, err := s.webPush.SubscriptionsForTopic("test-topic")
		require.Nil(t, err)

		require.Len(t, subs, 1)
		require.Equal(t, subs[0].Endpoint, testWebPushEndpoint)
		require.Equal(t, subs[0].P256dh, "p256dh-key")
		require.Equal(t, subs[0].Auth, "auth-key")
		require.Equal(t, subs[0].UserID, "")
	})
}

func TestServer_WebPush_TopicAdd_InvalidEndpoint(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		s := newTestServer(t, newTestConfigWithWebPush(t, databaseURL))

		response := request(t, s, "POST", "/v1/webpush", payloadForTopics(t, []string{"test-topic"}, "https://ddos-target.example.com/webpush"), nil)
		require.Equal(t, 400, response.Code)
		require.Equal(t, `{"code":40039,"http":400,"error":"invalid request: web push endpoint unknown"}`+"\n", response.Body.String())
	})
}

func TestServer_WebPush_EndpointRegex(t *testing.T) {
	// Synthetic endpoint samples representing each supported push service host shape.
	allowed := []string{
		// Google FCM (legacy send, webpush, preprod webpush)
		"https://fcm.googleapis.com/fcm/send/FAKETOKEN:APA91b-placeholder-not-a-real-token",
		"https://fcm.googleapis.com/wp/FAKETOKEN:APA91b-placeholder-not-a-real-token",
		"https://fcm.googleapis.com/preprod/wp/FAKETOKEN:APA91b-placeholder-not-a-real-token",
		"https://jmt17.google.com/fcm/send/FAKETOKEN:APA91b-placeholder-not-a-real-token",
		// Mozilla autopush (v1 legacy, v2 current, plus AWS-hosted infra)
		"https://updates.push.services.mozilla.com/wpush/v1/placeholder-not-a-real-token",
		"https://updates.push.services.mozilla.com/wpush/v2/placeholder-not-a-real-token",
		"https://autopush.mozaws.net/wpush/v1/placeholder-not-a-real-token",
		// Apple Web Push
		"https://web.push.apple.com/placeholder-not-a-real-token",
		// Microsoft WNS: instance-specific "wns2-<region>" prefix is wildcarded
		"https://wns2-bn3p.notify.windows.com/w/?token=placeholder",
		"https://wns2-ch1p.notify.windows.com/w/?token=placeholder",
		"https://wns2-par02p.notify.windows.com/w/?token=placeholder",
		"https://wns2-pn1p.notify.windows.com/w/?token=placeholder",
		"https://wns2-am3p.notify.windows.com/w/?token=placeholder",
	}
	denied := []string{
		// HTTP (not HTTPS)
		"http://fcm.googleapis.com/fcm/send/abc",
		// Unrelated host
		"https://attacker.example.com/webpush",
		// GHSA-w9hq-5jg7-q4j7 bypass: allowed host embedded in path
		"https://attacker.com/x.google.com/push",
		"https://attacker.example.com/fcm.googleapis.com/fcm/send/abc",
		"https://evil.test/web.push.apple.com/3/device/abc",
		"https://ntfytest.requestcatcher.com/path.google.com/push",
		"https://ntfytest.requestcatcher.com/a.google.com/toto",
		"https://ntfytest.requestcatcher.com/bypass.google.com/test",
		"https://webhook.site/86e94e2e-2af4-4a31-a80b-e2f335cc6495/path.google.com/push",
		"https://webhook.site/86e94e2e-2af4-4a31-a80b-e2f335cc6495/bypass.google.com/",
		// Allowed host as a prefix of a different host (no separating slash)
		"https://fcm.googleapis.com.attacker.com/fcm/send/abc",
		"https://web.push.apple.com.evil.test/tok",
		// Allowed host as a suffix of a different host (no separating dot)
		"https://evilgoogle.com/",
		"https://notapple.com/",
		// Credentials/userinfo in the URL pointing at a different host
		"https://fcm.googleapis.com@attacker.com/fcm/send/abc",
		// Previously allowed by the wildcard allowlist but not actually used by Web Push
		"https://api.push.apple.com/3/device/abc",
		"https://android.googleapis.com/send/xyz",
		"https://login.microsoft.com/anything",
		// Bare notify.windows.com with no subdomain label
		"https://notify.windows.com/w/?token=abc",
	}
	for _, endpoint := range allowed {
		require.Truef(t, webPushEndpointAllowed(endpoint), "expected endpoint to be allowed: %s", endpoint)
	}
	for _, endpoint := range denied {
		require.Falsef(t, webPushEndpointAllowed(endpoint), "expected endpoint to be denied: %s", endpoint)
	}
}

func TestServer_WebPush_EndpointAllowed_HostConfusion(t *testing.T) {
	// The allow-list must be checked against the host Go actually dials, not the raw string
	allowed := []string{
		"https://FCM.GoogleAPIs.com/fcm/send/abc",
		"https://AutoPush.MozAWS.net/wpush/v1/abc",
		"https://WNS2-BN3P.Notify.Windows.com/w/?token=abc",
		"https://fcm.googleapis.com:443/fcm/send/abc",
		"https://push.services.mozaws.net/wpush/v2/abc",
		// Harmless: the request still goes to the push service's host
		"https://user:pass@autopush.mozaws.net/wpush/v1/abc",
		"https://autopush.mozaws.net:9443/wpush/v1/abc",
		"https://fcm.googleapis.com:8443/fcm/send/abc",
		"https://fcm.googleapis.com",
	}
	denied := []string{
		// Authority ends early at '?', '#', '@' or ':port', so the suffix lands in query/fragment/path
		"https://10.0.0.5:9443?.mozaws.net/",
		"https://127.0.0.1?.notify.windows.com/w/",
		"https://10.0.0.5#.mozaws.net/",
		"https://169.254.169.254#.notify.windows.com/",
		"https://x.mozaws.net@10.0.0.5/wpush",
		"https://autopush.mozaws.net@evil.test/",
		"https://10.0.0.5:9443/.mozaws.net/",
		// Trailing dots and empty labels
		"https://fcm.googleapis.com./fcm/send/abc",
		"https://autopush.mozaws.net./wpush/v1/abc",
		"https://.mozaws.net/wpush/v1/abc",
		"https://mozaws.net/wpush/v1/abc",
		// Uppercase scheme tricks
		"HTTP://fcm.googleapis.com/fcm/send/abc",
		// Non-ASCII: lowercases to an allowed host, but is dialed as punycode (fcm.xn--googleapis-v2f.com)
		"https://fcm.googleap\u0130s.com/fcm/send/abc",
		"https://autopush.mozaws.ne\u0130/wpush/v1/abc",
		"https://evil.test\\.mozaws.net/",
	}
	for _, endpoint := range denied {
		require.Falsef(t, webPushEndpointAllowed(endpoint), "expected endpoint to be denied: %s", endpoint)
	}
	for _, endpoint := range allowed {
		require.Truef(t, webPushEndpointAllowed(endpoint), "expected endpoint to be allowed: %s", endpoint)
	}
}

func TestServer_WebPush_TopicAdd_HostConfusionBypass(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		s := newTestServer(t, newTestConfigWithWebPush(t, databaseURL))

		response := request(t, s, "POST", "/v1/webpush", payloadForTopics(t, []string{"test-topic"}, "https://10.0.0.5:9443?.mozaws.net/"), nil)
		require.Equal(t, 400, response.Code)
		require.Equal(t, `{"code":40039,"http":400,"error":"invalid request: web push endpoint unknown"}`+"\n", response.Body.String())
	})
}

func TestServer_WebPush_TopicAdd_BypassAttempt(t *testing.T) {
	// Regression test for GHSA-w9hq-5jg7-q4j7: the allow-list regex previously had no
	// end anchor, so a URL like https://attacker.example.com/x.google.com/... passed
	// validation and caused the server to deliver push payloads to attacker-controlled
	// endpoints (SSRF + message exfiltration via attacker-supplied p256dh key).
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		s := newTestServer(t, newTestConfigWithWebPush(t, databaseURL))

		response := request(t, s, "POST", "/v1/webpush", payloadForTopics(t, []string{"test-topic"}, "https://attacker.example.com/x.google.com/push"), nil)
		require.Equal(t, 400, response.Code)
		require.Equal(t, `{"code":40039,"http":400,"error":"invalid request: web push endpoint unknown"}`+"\n", response.Body.String())
	})
}

func TestServer_WebPush_TopicAdd_TooManyTopics(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		s := newTestServer(t, newTestConfigWithWebPush(t, databaseURL))

		topicList := make([]string, 51)
		for i := range topicList {
			topicList[i] = util.RandomString(5)
		}

		response := request(t, s, "POST", "/v1/webpush", payloadForTopics(t, topicList, testWebPushEndpoint), nil)
		require.Equal(t, 400, response.Code)
		require.Equal(t, `{"code":40040,"http":400,"error":"invalid request: too many web push topic subscriptions"}`+"\n", response.Body.String())
	})
}

func TestServer_WebPush_TopicAdd_TooManySubscriptionsSamePrefix(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		s := newTestServer(t, newTestConfigWithWebPush(t, databaseURL))

		// Rotating addresses within one /64 must not bypass the per-subscriber cap
		for i := 0; i < 10; i++ {
			overrideRemoteAddr := func(r *http.Request) {
				r.RemoteAddr = fmt.Sprintf("[2001:db8:9999:8888:%x::1]:1234", i+1)
			}
			response := request(t, s, "POST", "/v1/webpush", payloadForTopics(t, []string{"test-topic"}, fmt.Sprintf("%s%d", testWebPushEndpoint, i)), nil, overrideRemoteAddr)
			require.Equal(t, 200, response.Code)
		}
		overrideRemoteAddrSamePrefix := func(r *http.Request) {
			r.RemoteAddr = "[2001:db8:9999:8888:ffff::1]:1234"
		}
		response := request(t, s, "POST", "/v1/webpush", payloadForTopics(t, []string{"test-topic"}, testWebPushEndpoint+"10"), nil, overrideRemoteAddrSamePrefix)
		require.NotEqual(t, 200, response.Code)
		requireSubscriptionCount(t, s, "test-topic", 10)

		// A different /64 is unaffected
		overrideRemoteAddrOtherPrefix := func(r *http.Request) {
			r.RemoteAddr = "[2001:db8:9999:7777::1]:1234"
		}
		response = request(t, s, "POST", "/v1/webpush", payloadForTopics(t, []string{"test-topic"}, testWebPushEndpoint+"11"), nil, overrideRemoteAddrOtherPrefix)
		require.Equal(t, 200, response.Code)
		requireSubscriptionCount(t, s, "test-topic", 11)
	})
}

func TestServer_WebPush_TopicUnsubscribe(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		s := newTestServer(t, newTestConfigWithWebPush(t, databaseURL))

		addSubscription(t, s, testWebPushEndpoint, "test-topic")
		requireSubscriptionCount(t, s, "test-topic", 1)

		response := request(t, s, "POST", "/v1/webpush", payloadForTopicsWithKeys(t, []string{}, testWebPushEndpoint, testWebPushAuth, testWebPushP256dh), nil)
		require.Equal(t, 200, response.Code)
		require.Equal(t, `{"success":true}`+"\n", response.Body.String())

		requireSubscriptionCount(t, s, "test-topic", 0)
	})
}

func TestServer_WebPush_TopicUpdate_OtherAuthKeyForbidden(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		s := newTestServer(t, newTestConfigWithWebPush(t, databaseURL))

		addSubscription(t, s, testWebPushEndpoint, "test-topic")
		requireSubscriptionCount(t, s, "test-topic", 1)

		// Knowing the endpoint URL is not enough to replace the keys or topics (GHSA-c8r6-45rw-g75r)
		response := request(t, s, "POST", "/v1/webpush", payloadForTopics(t, []string{"other-topic"}, testWebPushEndpoint), nil)
		require.Equal(t, 403, response.Code)

		requireSubscriptionCount(t, s, "test-topic", 1)
		requireSubscriptionCount(t, s, "other-topic", 0)
	})
}

func TestServer_WebPush_Delete_EndpointOnlyIgnored(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		s := newTestServer(t, newTestConfigWithWebPush(t, databaseURL))

		addSubscription(t, s, testWebPushEndpoint, "test-topic")
		requireSubscriptionCount(t, s, "test-topic", 1)

		// Knowing the endpoint URL is not enough to delete the subscription (GHSA-c8r6-45rw-g75r)
		response := request(t, s, "DELETE", "/v1/webpush", fmt.Sprintf(`{"endpoint":"%s"}`, testWebPushEndpoint), nil)
		require.Equal(t, 200, response.Code)
		response = request(t, s, "DELETE", "/v1/webpush", fmt.Sprintf(`{"endpoint":"%s","auth":"wrong-auth"}`, testWebPushEndpoint), nil)
		require.Equal(t, 200, response.Code)

		requireSubscriptionCount(t, s, "test-topic", 1)
	})
}

func TestServer_WebPush_Delete_OwningUser(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		s := newTestServer(t, configureAuth(t, newTestConfigWithWebPush(t, databaseURL)))
		require.Nil(t, s.userManager.AddUser("ben", "ben", user.RoleUser, false, false))
		require.Nil(t, s.userManager.AddUser("phil", "phil", user.RoleUser, false, false))
		u, err := s.userManager.User("ben")
		require.Nil(t, err)
		require.Nil(t, s.webPush.UpsertSubscription(testWebPushEndpoint, testWebPushAuth, testWebPushP256dh, u.ID, netip.MustParseAddr("1.2.3.4"), []string{"test-topic"}))

		// Older web apps send only the endpoint; that still works for the owning user, but not for others
		response := request(t, s, "DELETE", "/v1/webpush", fmt.Sprintf(`{"endpoint":"%s"}`, testWebPushEndpoint), map[string]string{
			"Authorization": util.BasicAuth("phil", "phil"),
		})
		require.Equal(t, 200, response.Code)
		requireSubscriptionCount(t, s, "test-topic", 1)

		response = request(t, s, "DELETE", "/v1/webpush", fmt.Sprintf(`{"endpoint":"%s"}`, testWebPushEndpoint), map[string]string{
			"Authorization": util.BasicAuth("ben", "ben"),
		})
		require.Equal(t, 200, response.Code)
		requireSubscriptionCount(t, s, "test-topic", 0)
	})
}

func TestServer_WebPush_Delete(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		s := newTestServer(t, newTestConfigWithWebPush(t, databaseURL))

		addSubscription(t, s, testWebPushEndpoint, "test-topic")
		requireSubscriptionCount(t, s, "test-topic", 1)

		response := request(t, s, "DELETE", "/v1/webpush", fmt.Sprintf(`{"endpoint":"%s","auth":"%s"}`, testWebPushEndpoint, testWebPushAuth), nil)
		require.Equal(t, 200, response.Code)
		require.Equal(t, `{"success":true}`+"\n", response.Body.String())

		requireSubscriptionCount(t, s, "test-topic", 0)
	})
}

func TestServer_WebPush_TopicSubscribeProtected_Allowed(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		config := configureAuth(t, newTestConfigWithWebPush(t, databaseURL))
		config.AuthDefault = user.PermissionDenyAll
		s := newTestServer(t, config)

		require.Nil(t, s.userManager.AddUser("ben", "ben", user.RoleUser, false, false))
		require.Nil(t, s.userManager.AllowAccess("ben", "test-topic", user.PermissionReadWrite))

		response := request(t, s, "POST", "/v1/webpush", payloadForTopics(t, []string{"test-topic"}, testWebPushEndpoint), map[string]string{
			"Authorization": util.BasicAuth("ben", "ben"),
		})
		require.Equal(t, 200, response.Code)
		require.Equal(t, `{"success":true}`+"\n", response.Body.String())

		subs, err := s.webPush.SubscriptionsForTopic("test-topic")
		require.Nil(t, err)
		require.Len(t, subs, 1)
		require.True(t, strings.HasPrefix(subs[0].UserID, "u_"))
	})
}

func TestServer_WebPush_TopicSubscribeProtected_Denied(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		config := configureAuth(t, newTestConfigWithWebPush(t, databaseURL))
		config.AuthDefault = user.PermissionDenyAll
		s := newTestServer(t, config)

		response := request(t, s, "POST", "/v1/webpush", payloadForTopics(t, []string{"test-topic"}, testWebPushEndpoint), nil)
		require.Equal(t, 403, response.Code)

		requireSubscriptionCount(t, s, "test-topic", 0)
	})
}

func TestServer_WebPush_DeleteAccountUnsubscribe(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		config := configureAuth(t, newTestConfigWithWebPush(t, databaseURL))
		s := newTestServer(t, config)

		require.Nil(t, s.userManager.AddUser("ben", "ben", user.RoleUser, false, false))
		require.Nil(t, s.userManager.AllowAccess("ben", "test-topic", user.PermissionReadWrite))

		response := request(t, s, "POST", "/v1/webpush", payloadForTopics(t, []string{"test-topic"}, testWebPushEndpoint), map[string]string{
			"Authorization": util.BasicAuth("ben", "ben"),
		})

		require.Equal(t, 200, response.Code)
		require.Equal(t, `{"success":true}`+"\n", response.Body.String())

		requireSubscriptionCount(t, s, "test-topic", 1)

		request(t, s, "DELETE", "/v1/account", `{"password":"ben"}`, map[string]string{
			"Authorization": util.BasicAuth("ben", "ben"),
		})
		// should've been deleted with the account
		requireSubscriptionCount(t, s, "test-topic", 0)
	})
}

func TestServer_WebPush_Publish(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		s := newTestServer(t, newTestConfigWithWebPush(t, databaseURL))

		var received atomic.Bool
		pushService := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, err := io.ReadAll(r.Body)
			require.Nil(t, err)
			require.Equal(t, "/push-receive", r.URL.Path)
			require.Equal(t, "high", r.Header.Get("Urgency"))
			require.Equal(t, "", r.Header.Get("Topic"))
			received.Store(true)
		}))
		defer pushService.Close()

		addSubscription(t, s, pushService.URL+"/push-receive", "test-topic")
		request(t, s, "POST", "/test-topic", "web push test", nil)

		waitFor(t, func() bool {
			return received.Load()
		})
	})
}

func TestServer_WebPush_Publish_RemoveOnError(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		s := newTestServer(t, newTestConfigWithWebPush(t, databaseURL))

		var received atomic.Bool
		pushService := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, err := io.ReadAll(r.Body)
			require.Nil(t, err)
			w.WriteHeader(http.StatusGone)
			received.Store(true)
		}))
		defer pushService.Close()

		addSubscription(t, s, pushService.URL+"/push-receive", "test-topic", "test-topic-abc")
		requireSubscriptionCount(t, s, "test-topic", 1)
		requireSubscriptionCount(t, s, "test-topic-abc", 1)

		request(t, s, "POST", "/test-topic", "web push test", nil)

		// Receiving the 410 should've caused the publisher to expire all subscriptions on the endpoint
		waitFor(t, func() bool {
			subs, err := s.webPush.SubscriptionsForTopic("test-topic")
			require.Nil(t, err)
			return len(subs) == 0
		})
		requireSubscriptionCount(t, s, "test-topic-abc", 0)
	})
}

func TestServer_WebPush_Publish_SkipsAfterReservation(t *testing.T) {
	forEachBackendAndAccessCache(t, func(t *testing.T, databaseURL string, accessCache bool) {
		s := newTestServerWithWebPushAuth(t, databaseURL, accessCache, user.PermissionReadWrite)
		require.Nil(t, s.userManager.AddUser("phil", "phil", user.RoleUser, false, false))
		require.Nil(t, s.userManager.AddUser("ben", "ben", user.RoleUser, false, false))
		require.Nil(t, s.userManager.AddUser("admin", "admin", user.RoleAdmin, false, false))
		push := newTestWebPushReceiver(t)
		addSubscriptionForUser(t, s, push.URL("/anon"), "", "secret-topic")
		addSubscriptionForUser(t, s, push.URL("/phil"), testUserID(t, s, "phil"), "secret-topic")
		addSubscriptionForUser(t, s, push.URL("/ben"), testUserID(t, s, "ben"), "secret-topic")
		addSubscriptionForUser(t, s, push.URL("/admin"), testUserID(t, s, "admin"), "secret-topic")

		// Everyone receives while the topic is public
		publishWebPushTestMessage(s, "secret-topic")
		require.Equal(t, map[string]int{"/anon": 1, "/phil": 1, "/ben": 1, "/admin": 1}, push.Counts())

		// The owner reserves it as deny-all: only the owner and the admin keep receiving
		require.Nil(t, s.userManager.AddReservation("phil", "secret-topic", user.PermissionDenyAll, 0))
		publishWebPushTestMessage(s, "secret-topic")
		require.Equal(t, map[string]int{"/anon": 1, "/phil": 2, "/ben": 1, "/admin": 2}, push.Counts())

		// Skipped, not deleted
		requireSubscriptionCount(t, s, "secret-topic", 4)
	})
}

func TestServer_WebPush_Publish_SkipsRevokedAccessAndResumes(t *testing.T) {
	forEachBackendAndAccessCache(t, func(t *testing.T, databaseURL string, accessCache bool) {
		s := newTestServerWithWebPushAuth(t, databaseURL, accessCache, user.PermissionDenyAll)
		require.Nil(t, s.userManager.AddUser("admin", "admin", user.RoleAdmin, false, false))
		require.Nil(t, s.userManager.AddUser("ben", "ben", user.RoleUser, false, false))
		require.Nil(t, s.userManager.AllowAccess("ben", "alerts", user.PermissionRead))
		push := newTestWebPushReceiver(t)
		addSubscriptionForUser(t, s, push.URL("/ben"), testUserID(t, s, "ben"), "alerts")

		// Delivered while ben has access
		publishWebPushTestMessage(s, "alerts")
		require.Equal(t, 1, push.Count("/ben"))

		// Admin revokes access: no longer delivered, but the subscription stays
		response := request(t, s, "DELETE", "/v1/users/access", `{"username":"ben","topic":"alerts"}`, map[string]string{
			"Authorization": util.BasicAuth("admin", "admin"),
		})
		require.Equal(t, 200, response.Code)
		publishWebPushTestMessage(s, "alerts")
		require.Equal(t, 1, push.Count("/ben"))
		requireSubscriptionCount(t, s, "alerts", 1)

		// Access granted again: delivered again without re-subscribing
		require.Nil(t, s.userManager.AllowAccess("ben", "alerts", user.PermissionRead))
		publishWebPushTestMessage(s, "alerts")
		require.Equal(t, 2, push.Count("/ben"))
	})
}

func TestServer_WebPush_Publish_SkipsAnonymousAfterAccessChange(t *testing.T) {
	forEachBackendAndAccessCache(t, func(t *testing.T, databaseURL string, accessCache bool) {
		s := newTestServerWithWebPushAuth(t, databaseURL, accessCache, user.PermissionDenyAll)
		require.Nil(t, s.userManager.AllowAccess(user.Everyone, "alerts", user.PermissionRead))
		push := newTestWebPushReceiver(t)
		addSubscriptionForUser(t, s, push.URL("/anon"), "", "alerts")

		publishWebPushTestMessage(s, "alerts")
		require.Equal(t, 1, push.Count("/anon"))

		require.Nil(t, s.userManager.ResetAccess(user.Everyone, "alerts"))
		publishWebPushTestMessage(s, "alerts")
		require.Equal(t, 1, push.Count("/anon"))
	})
}

func TestServer_WebPush_Publish_SkipsTermsOverdueAndResumes(t *testing.T) {
	forEachBackendAndAccessCache(t, func(t *testing.T, databaseURL string, accessCache bool) {
		conf := configureAuth(t, newTestConfigWithWebPush(t, databaseURL))
		conf.AuthAccessCacheEnabled = accessCache
		configureTestTerms(conf, -time.Hour)
		s := newTestServer(t, conf)
		require.Nil(t, s.userManager.AddUser("ben", "ben", user.RoleUser, false, false))
		push := newTestWebPushReceiver(t)
		addSubscriptionForUser(t, s, push.URL("/ben"), testUserID(t, s, "ben"), "alerts")
		addSubscriptionForUser(t, s, push.URL("/anon"), "", "alerts")

		// Neither delivered, nor can the subscription be renewed
		publishWebPushTestMessage(s, "alerts")
		require.Equal(t, map[string]int{"/anon": 1}, push.Counts())
		response := request(t, s, "POST", "/v1/webpush", payloadForTopics(t, []string{"alerts"}, testWebPushEndpoint), map[string]string{
			"Authorization": util.BasicAuth("ben", "ben"),
		})
		require.Equal(t, 403, response.Code)
		require.Equal(t, 40303, toHTTPError(t, response.Body.String()).Code)

		// Delivered again without re-subscribing once the terms are accepted
		require.Nil(t, s.userManager.AcceptTerms(testUserID(t, s, "ben")))
		publishWebPushTestMessage(s, "alerts")
		require.Equal(t, map[string]int{"/anon": 2, "/ben": 1}, push.Counts())
	})
}

func TestServer_WebPush_Publish_SkipsSoftDeletedUser(t *testing.T) {
	forEachBackendAndAccessCache(t, func(t *testing.T, databaseURL string, accessCache bool) {
		s := newTestServerWithWebPushAuth(t, databaseURL, accessCache, user.PermissionReadWrite)
		require.Nil(t, s.userManager.AddUser("ben", "ben", user.RoleUser, false, false))
		require.Nil(t, s.userManager.AddUser("admin", "admin", user.RoleAdmin, false, false))
		ben, err := s.userManager.User("ben")
		require.Nil(t, err)
		admin, err := s.userManager.User("admin")
		require.Nil(t, err)
		push := newTestWebPushReceiver(t)
		addSubscriptionForUser(t, s, push.URL("/ben"), ben.ID, "public-topic", ben.SyncTopic)
		addSubscriptionForUser(t, s, push.URL("/admin"), admin.ID, "public-topic")

		publishWebPushTestMessage(s, "public-topic")
		publishWebPushTestMessage(s, ben.SyncTopic)
		require.Equal(t, map[string]int{"/ben": 2, "/admin": 1}, push.Counts())

		// Marked for deletion, rows not cleaned up: nothing is delivered, not even on a public or the sync topic
		require.Nil(t, s.userManager.MarkUserRemoved(ben))
		require.Nil(t, s.userManager.MarkUserRemoved(admin))
		publishWebPushTestMessage(s, "public-topic")
		publishWebPushTestMessage(s, ben.SyncTopic)
		require.Equal(t, map[string]int{"/ben": 2, "/admin": 1}, push.Counts())
	})
}

func TestServer_WebPush_Publish_SkipsUnknownUser(t *testing.T) {
	forEachBackendAndAccessCache(t, func(t *testing.T, databaseURL string, accessCache bool) {
		s := newTestServerWithWebPushAuth(t, databaseURL, accessCache, user.PermissionReadWrite)
		require.Nil(t, s.userManager.AddUser("ben", "ben", user.RoleUser, false, false))
		oldID := testUserID(t, s, "ben")
		push := newTestWebPushReceiver(t)
		addSubscriptionForUser(t, s, push.URL("/old-ben"), oldID, "public-topic")

		// The user is gone (web push rows left behind) and the name is taken again: the old ID gets
		// nothing, even though anonymous users could read the topic
		require.Nil(t, s.userManager.RemoveUser("ben"))
		require.Nil(t, s.userManager.AddUser("ben", "ben", user.RoleUser, false, false))
		require.NotEqual(t, oldID, testUserID(t, s, "ben"))
		publishWebPushTestMessage(s, "public-topic")
		require.Equal(t, 0, push.Count("/old-ben"))
	})
}

func TestServer_WebPush_Expiry(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		s := newTestServer(t, newTestConfigWithWebPush(t, databaseURL))

		var received atomic.Bool

		pushService := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, err := io.ReadAll(r.Body)
			require.Nil(t, err)
			w.WriteHeader(200)
			w.Write([]byte(``))
			received.Store(true)
		}))
		defer pushService.Close()

		endpoint := pushService.URL + "/push-receive"
		addSubscription(t, s, endpoint, "test-topic")
		requireSubscriptionCount(t, s, "test-topic", 1)

		require.Nil(t, s.webPush.SetSubscriptionUpdatedAt(endpoint, time.Now().Add(-55*24*time.Hour).Unix()))

		s.pruneAndNotifyWebPushSubscriptions()
		requireSubscriptionCount(t, s, "test-topic", 1)

		waitFor(t, func() bool {
			return received.Load()
		})

		require.Nil(t, s.webPush.SetSubscriptionUpdatedAt(endpoint, time.Now().Add(-60*24*time.Hour).Unix()))

		s.pruneAndNotifyWebPushSubscriptions()
		waitFor(t, func() bool {
			subs, err := s.webPush.SubscriptionsForTopic("test-topic")
			require.Nil(t, err)
			return len(subs) == 0
		})
	})
}

func TestServer_WebPush_Publish_SkipsStoredEndpointNotAllowed(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		s := newTestServer(t, newTestConfigWithWebPush(t, databaseURL))

		// Stored before the allow-list was tightened; the real host is the local listener
		var connections atomic.Int32
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		require.Nil(t, err)
		defer listener.Close()
		go func() {
			for {
				conn, err := listener.Accept()
				if err != nil {
					return
				}
				connections.Add(1)
				conn.Close()
			}
		}()
		addSubscription(t, s, "https://"+listener.Addr().String()+"?.mozaws.net/", "test-topic")

		s.publishToWebPushEndpoints(s.visitor(netip.MustParseAddr("9.9.9.9"), nil), model.NewDefaultMessage("test-topic", "message"))
		require.Equal(t, int32(0), connections.Load())
		requireSubscriptionCount(t, s, "test-topic", 0)
	})
}

func TestServer_WebPush_Send_DoesNotFollowRedirects(t *testing.T) {
	s := newTestServer(t, newTestConfigWithWebPush(t, ""))

	var redirected atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirected.Add(1)
	}))
	defer target.Close()
	pushService := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/internal", http.StatusTemporaryRedirect)
	}))
	defer pushService.Close()

	require.NotNil(t, s.sendWebPushNotification(newTestWebPushSubscription(pushService.URL+"/push-receive"), []byte("message")))
	require.Equal(t, int32(0), redirected.Load())
}

func TestServer_WebPush_Send_ClosesResponseBody(t *testing.T) {
	s := newTestServer(t, newTestConfigWithWebPush(t, ""))

	// A closed (and drained) body lets the transport reuse the connection, so both sends
	// must share a single connection; an unclosed body forces a new connection per send.
	var newConns atomic.Int32
	pushService := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, err := io.ReadAll(r.Body)
		require.Nil(t, err)
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte(strings.Repeat("x", 1024)))
	}))
	pushService.Config.ConnState = func(conn net.Conn, state http.ConnState) {
		if state == http.StateNew {
			newConns.Add(1)
		}
	}
	pushService.Start()
	defer pushService.Close()

	sub := newTestWebPushSubscription(pushService.URL + "/push-receive")
	require.Nil(t, s.sendWebPushNotification(sub, []byte("message 1")))
	require.Nil(t, s.sendWebPushNotification(sub, []byte("message 2")))
	require.Equal(t, int32(1), newConns.Load())
}

func TestServer_WebPush_Send_Timeout(t *testing.T) {
	s := newTestServer(t, newTestConfigWithWebPush(t, ""))

	// Shorten the client timeout so a push service that never responds fails fast
	originalClient := webPushHTTPClient
	webPushHTTPClient = &http.Client{
		Timeout: 300 * time.Millisecond,
	}
	defer func() {
		webPushHTTPClient = originalClient
	}()

	unblock := make(chan struct{})
	pushService := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-unblock
	}))
	defer pushService.Close()
	defer close(unblock)

	endpoint := pushService.URL + "/push-receive"
	addSubscription(t, s, endpoint, "test-topic")
	done := make(chan error, 1)
	go func() {
		done <- s.sendWebPushNotification(newTestWebPushSubscription(endpoint), []byte("message"))
	}()
	select {
	case err := <-done:
		require.NotNil(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("web push send did not time out")
	}

	// A timeout is temporary, so the subscription is kept for the next message
	requireSubscriptionCount(t, s, "test-topic", 1)
}

func TestServer_WebPush_Send_RecordSize(t *testing.T) {
	s := newTestServer(t, newTestConfigWithWebPush(t, ""))
	endpoint, bodyLen := newTestWebPushBodyLenReceiver(t)
	sub := newTestWebPushSubscription(endpoint)

	// By default the body is padded to the webpush-go maximum record size
	require.Nil(t, s.sendWebPushNotification(sub, []byte("message")))
	require.Equal(t, int32(webpush.MaxRecordSize), bodyLen.Load())

	// Mozilla endpoints (e.g. Firefox for Android) must use the smaller record size, or
	// Mozilla rejects the padded body with HTTP 413 (see #2202)
	setTestWebPushSendMozilla(t, true)
	require.Nil(t, s.sendWebPushNotification(sub, []byte("message")))
	require.Equal(t, int32(webPushMozillaRecordSize), bodyLen.Load())

	// The longest message that fits, and one byte more, which is not sent
	require.Nil(t, s.sendWebPushNotification(sub, make([]byte, webPushMozillaPayloadSizeLimit)))
	require.Equal(t, int32(webPushMozillaRecordSize), bodyLen.Load())
	require.ErrorIs(t, s.sendWebPushNotification(sub, make([]byte, webPushMozillaPayloadSizeLimit+1)), webpush.ErrMaxPadExceeded)
}

func TestServer_WebPush_Publish_LongMessageMozillaFitsSmallRecord(t *testing.T) {
	s := newTestServer(t, newTestConfigWithWebPush(t, ""))
	endpoint, bodyLen := newTestWebPushBodyLenReceiver(t)
	addSubscription(t, s, endpoint, "test-topic")

	// A message that fits the default record, but not the Mozilla one, is cut further for Mozilla
	// endpoints, so Firefox for Android does not reject it with HTTP 413 (see #2202)
	setTestWebPushSendMozilla(t, true)
	request(t, s, "POST", "/test-topic", strings.Repeat("x", 3500), nil)
	waitFor(t, func() bool {
		return bodyLen.Load() > 0
	})
	require.Equal(t, int32(webPushMozillaRecordSize), bodyLen.Load())

	// Other endpoints still get the longer payload
	setTestWebPushSendMozilla(t, false)
	bodyLen.Store(0)
	request(t, s, "POST", "/test-topic", strings.Repeat("x", 3500), nil)
	waitFor(t, func() bool {
		return bodyLen.Load() > 0
	})
	require.Equal(t, int32(webpush.MaxRecordSize), bodyLen.Load())
}

func TestServer_WebPush_Send_TooLargeKeepsSubscription(t *testing.T) {
	s := newTestServer(t, newTestConfigWithWebPush(t, ""))

	pushService := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusRequestEntityTooLarge)
	}))
	defer pushService.Close()

	endpoint := pushService.URL + "/push-receive"
	addSubscription(t, s, endpoint, "test-topic")
	require.Nil(t, s.sendWebPushNotification(newTestWebPushSubscription(endpoint), []byte("message")))
	requireSubscriptionCount(t, s, "test-topic", 1)
}

func TestWebPushEndpointMozilla(t *testing.T) {
	tests := []struct {
		name     string
		endpoint string
		expected bool
	}{
		{
			name:     "Mozilla",
			endpoint: "https://updates.push.services.mozilla.com/wpush/v2/AAAB",
			expected: true,
		},
		{
			name:     "Mozilla host suffix",
			endpoint: "https://foo.mozaws.net/push",
			expected: true,
		},
		{
			name:     "Mozilla uppercase",
			endpoint: "https://UPDATES.PUSH.SERVICES.MOZILLA.COM/wpush/v2/AAAB",
			expected: true,
		},
		{
			name:     "Google",
			endpoint: "https://fcm.googleapis.com/fcm/send/AAAB",
			expected: false,
		},
		{
			name:     "Apple",
			endpoint: "https://web.push.apple.com/push/AAAB",
			expected: false,
		},
		{
			name:     "invalid URL",
			endpoint: "not a url",
			expected: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.expected, webPushEndpointMozilla(tt.endpoint))
		})
	}
}

func TestServer_WebPush_Send_NetworkErrorKeepsSubscription(t *testing.T) {
	s := newTestServer(t, newTestConfigWithWebPush(t, ""))

	// A push service that is down (connection refused) must not cost every user their subscription
	pushService := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
	}))
	endpoint := pushService.URL + "/push-receive"
	pushService.Close()
	addSubscription(t, s, endpoint, "test-topic")
	require.NotNil(t, s.sendWebPushNotification(newTestWebPushSubscription(endpoint), []byte("message")))
	requireSubscriptionCount(t, s, "test-topic", 1)
}

func TestServer_WebPush_Send_OversizedPayloadKeepsSubscription(t *testing.T) {
	s := newTestServer(t, newTestConfigWithWebPush(t, ""))

	// A payload that does not fit into a record is a local encoding error, so it must not cost the subscription
	receiver := newTestWebPushReceiver(t)
	endpoint := receiver.URL("/push-receive")
	addSubscription(t, s, endpoint, "test-topic")
	err := s.sendWebPushNotification(newTestWebPushSubscription(endpoint), []byte(strings.Repeat("x", 4000)))
	require.ErrorIs(t, err, webpush.ErrMaxPadExceeded)
	require.Equal(t, 0, receiver.Count("/push-receive"))
	requireSubscriptionCount(t, s, "test-topic", 1)
}

func TestServer_WebPush_Publish_LongMessageKeepsSubscription(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		s := newTestServer(t, newTestConfigWithWebPush(t, databaseURL))

		// A long message used to exceed the Web Push record size, which removed the subscription
		receiver := newTestWebPushReceiver(t)
		endpoint := receiver.URL("/push-receive")
		addSubscription(t, s, endpoint, "test-topic")
		request(t, s, "POST", "/test-topic", strings.Repeat("x", 4000), nil)

		waitFor(t, func() bool {
			return receiver.Count("/push-receive") == 1
		})
		requireSubscriptionCount(t, s, "test-topic", 1)
	})
}

func TestMarshalWebPushMessagePayload_Truncates(t *testing.T) {
	// Multi-byte characters and characters that are escaped in JSON (quotes, newlines) must not be split
	m := model.NewDefaultMessage("test-topic", strings.Repeat("x", 3000)+strings.Repeat("ä\"\n", 300))
	m.Title = strings.Repeat("ö", 100)
	original, originalTitle := m.Message, m.Title

	payload, err := marshalWebPushMessagePayload("https://ntfy.example.com/test-topic", m, webPushPayloadSizeLimit)
	require.Nil(t, err)
	require.LessOrEqual(t, len(payload), webPushPayloadSizeLimit)
	require.True(t, json.Valid(payload))
	require.Equal(t, original, m.Message) // Original message is never modified
	require.Equal(t, originalTitle, m.Title)

	var decoded webPushPayload
	require.Nil(t, json.Unmarshal(payload, &decoded))
	require.NotEmpty(t, decoded.Message.Message)
	require.Less(t, len(decoded.Message.Message), len(original))
	require.True(t, strings.HasPrefix(original, decoded.Message.Message))
	require.True(t, utf8.ValidString(decoded.Message.Message))
	require.Equal(t, originalTitle, decoded.Message.Title) // Only the body is cut
}

func init() {
	// Tests deliver to local push services (httptest), which the allow-list rejects
	webPushSendAllowed = func(endpoint string) bool {
		return webPushEndpointAllowed(endpoint) || strings.HasPrefix(endpoint, "http://127.0.0.1:")
	}
}

func newTestWebPushSubscription(endpoint string) *wpush.Subscription {
	return &wpush.Subscription{
		Endpoint: endpoint,
		Auth:     testWebPushAuth,
		P256dh:   testWebPushP256dh,
	}
}

// newTestWebPushBodyLenReceiver starts a push service that records the body length of the last push
func newTestWebPushBodyLenReceiver(t *testing.T) (endpoint string, bodyLen *atomic.Int32) {
	bodyLen = &atomic.Int32{}
	pushService := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		require.Nil(t, err)
		bodyLen.Store(int32(len(body)))
		w.WriteHeader(http.StatusCreated)
	}))
	t.Cleanup(pushService.Close)
	return pushService.URL + "/push-receive", bodyLen
}

// setTestWebPushSendMozilla treats every endpoint as a Mozilla one (or none), until the test ends
func setTestWebPushSendMozilla(t *testing.T, mozilla bool) {
	original := webPushSendMozilla
	webPushSendMozilla = func(endpoint string) bool {
		return mozilla
	}
	t.Cleanup(func() {
		webPushSendMozilla = original
	})
}

func payloadForTopics(t *testing.T, topics []string, endpoint string) string {
	return payloadForTopicsWithKeys(t, topics, endpoint, "auth-key", "p256dh-key")
}

func payloadForTopicsWithKeys(t *testing.T, topics []string, endpoint, auth, p256dh string) string {
	topicsJSON, err := json.Marshal(topics)
	require.Nil(t, err)

	return fmt.Sprintf(`{
		"topics": %s,
		"endpoint": "%s",
		"p256dh": "%s",
		"auth": "%s"
	}`, topicsJSON, endpoint, p256dh, auth)
}

func addSubscription(t *testing.T, s *Server, endpoint string, topics ...string) {
	addSubscriptionForUser(t, s, endpoint, "", topics...) // Anonymous, since a user ID must exist to receive messages
}

func addSubscriptionForUser(t *testing.T, s *Server, endpoint, userID string, topics ...string) {
	require.Nil(t, s.webPush.UpsertSubscription(endpoint, testWebPushAuth, testWebPushP256dh, userID, netip.MustParseAddr("1.2.3.4"), topics)) // Test auth and p256dh
}

func forEachBackendAndAccessCache(t *testing.T, f func(t *testing.T, databaseURL string, accessCache bool)) {
	t.Run("access-cache-off", func(t *testing.T) {
		forEachBackend(t, func(t *testing.T, databaseURL string) {
			f(t, databaseURL, false)
		})
	})
	t.Run("access-cache-on", func(t *testing.T) {
		forEachBackend(t, func(t *testing.T, databaseURL string) {
			f(t, databaseURL, true)
		})
	})
}

func newTestServerWithWebPushAuth(t *testing.T, databaseURL string, accessCache bool, defaultAccess user.Permission) *Server {
	conf := configureAuth(t, newTestConfigWithWebPush(t, databaseURL))
	conf.AuthAccessCacheEnabled = accessCache
	conf.AuthDefault = defaultAccess
	return newTestServer(t, conf)
}

func testUserID(t *testing.T, s *Server, username string) string {
	u, err := s.userManager.User(username)
	require.Nil(t, err)
	return u.ID
}

// publishWebPushTestMessage sends synchronously, so counts can be asserted right after
func publishWebPushTestMessage(s *Server, topic string) {
	s.publishToWebPushEndpoints(s.visitor(netip.MustParseAddr("9.9.9.9"), nil), model.NewDefaultMessage(topic, "message"))
}

// testWebPushReceiver is a local push service that counts deliveries per URL path
type testWebPushReceiver struct {
	server *httptest.Server
	counts map[string]int
	mu     sync.Mutex // Protects counts
}

func newTestWebPushReceiver(t *testing.T) *testWebPushReceiver {
	r := &testWebPushReceiver{
		counts: make(map[string]int),
	}
	r.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.counts[req.URL.Path]++
	}))
	t.Cleanup(r.server.Close)
	return r
}

func (r *testWebPushReceiver) URL(path string) string {
	return r.server.URL + path
}

func (r *testWebPushReceiver) Count(path string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.counts[path]
}

func (r *testWebPushReceiver) Counts() map[string]int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return maps.Clone(r.counts)
}

func requireSubscriptionCount(t *testing.T, s *Server, topic string, expectedLength int) {
	subs, err := s.webPush.SubscriptionsForTopic(topic)
	require.Nil(t, err)
	require.Len(t, subs, expectedLength)
}

func newTestConfigWithWebPush(t *testing.T, databaseURL string) *Config {
	conf := newTestConfig(t, databaseURL)
	privateKey, publicKey, err := webpush.GenerateVAPIDKeys()
	require.Nil(t, err)
	if conf.DatabaseURL == "" {
		conf.WebPushFile = filepath.Join(t.TempDir(), "webpush.db")
	}
	conf.WebPushEmailAddress = "testing@example.com"
	conf.WebPushPrivateKey = privateKey
	conf.WebPushPublicKey = publicKey
	return conf
}
