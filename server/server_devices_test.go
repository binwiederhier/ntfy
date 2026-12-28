package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
	"heckel.io/ntfy/v2/device"
	"heckel.io/ntfy/v2/metrics"
	"heckel.io/ntfy/v2/user"
	"heckel.io/ntfy/v2/util"
)

func TestServer_Devices_Disabled(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		s := newTestServer(t, newTestConfig(t, databaseURL))
		rr := request(t, s, "POST", "/v1/devices", `{"fid":"t1","platform":"ios","version":"1.9.0","topics":[{"topic":"alerts"}]}`, nil)
		require.Equal(t, 404, rr.Code)
	})
}

func TestServer_Devices_DuplicateTopics(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		s := newTestServerWithDevices(t, newTestConfig(t, databaseURL))
		rr := request(t, s, "POST", "/v1/devices", `{"fid":"t1","platform":"ios","version":"1.9.0","delivery":"device","topics":[{"topic":"news"},{"topic":"news"}]}`, nil)
		require.Equal(t, 200, rr.Code)
		targets, err := s.devices.TargetsForTopic(context.Background(), "news")
		require.Nil(t, err)
		require.Len(t, targets, 1)
	})
}

func TestServer_Devices_RegisterAndUpdate(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		s := newTestServerWithDevices(t, newTestConfig(t, databaseURL))

		rr := request(t, s, "POST", "/v1/devices", `{"fid":"t1","platform":"ios","version":"1.9.0","topics":[{"topic":"alerts"},{"topic":"news"}]}`, nil)
		require.Equal(t, 200, rr.Code)
		resp := toDeviceResponse(t, rr.Body.String())
		require.True(t, resp.Success)
		require.True(t, strings.HasPrefix(resp.ID, "d_"))
		require.Equal(t, "topic", resp.RequestedDelivery) // The default for new devices
		require.Empty(t, resp.Rejected)
		require.NotContains(t, rr.Body.String(), "refresh_interval")
		require.NotContains(t, rr.Body.String(), "fcm_topics")
		require.Contains(t, rr.Body.String(), `"requested_delivery":"topic"`)

		targets, err := s.devices.TargetsForTopic(context.Background(), "news")
		require.Nil(t, err)
		require.Empty(t, targets) // The app is on FCM topics (no delivery means topic)

		// Same device, new FID and topics
		rr = request(t, s, "POST", "/v1/devices", `{"id":"`+resp.ID+`","fid":"t2","platform":"ios","version":"1.9.1","delivery":"topic","topics":[{"topic":"backups"}]}`, nil)
		require.Equal(t, 200, rr.Code)
		require.Equal(t, resp.ID, toDeviceResponse(t, rr.Body.String()).ID)
		count, err := s.devices.Count()
		require.Nil(t, err)
		require.Equal(t, 1, count)
	})
}

func TestServer_Devices_DefaultDeliveryDevice(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		conf := newTestConfig(t, databaseURL)
		conf.FirebaseDefaultDelivery = "device"
		s := newTestServerWithDevices(t, conf)

		// The server wants FID, but sends follow the app, which is still on FCM topics
		rr := request(t, s, "POST", "/v1/devices", `{"fid":"t1","platform":"ios","version":"1.9.0","delivery":"topic","topics":[{"topic":"news"}]}`, nil)
		require.Equal(t, 200, rr.Code)
		resp := toDeviceResponse(t, rr.Body.String())
		require.Equal(t, "device", resp.RequestedDelivery)
		targets, err := s.devices.TargetsForTopic(context.Background(), "news")
		require.Nil(t, err)
		require.Empty(t, targets)

		// The app reports FID: from now on it gets FID sends
		rr = request(t, s, "POST", "/v1/devices", `{"id":"`+resp.ID+`","fid":"t1","platform":"ios","version":"1.9.0","delivery":"device","topics":[{"topic":"news"}]}`, nil)
		require.Equal(t, 200, rr.Code)
		require.Equal(t, "device", toDeviceResponse(t, rr.Body.String()).RequestedDelivery)
		targets, err = s.devices.TargetsForTopic(context.Background(), "news")
		require.Nil(t, err)
		require.Len(t, targets, 1)
		require.Equal(t, resp.ID, targets[0].DeviceID)
		require.Equal(t, "t1", targets[0].FID)
		require.Equal(t, device.PlatformIOS, targets[0].Platform)
	})
}

func TestServer_Devices_ClientDeviceWithServerTopic(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		// The dev toggle: the app reports FID although the server wants topic, and gets FID sends
		s := newTestServerWithDevices(t, newTestConfig(t, databaseURL))
		rr := request(t, s, "POST", "/v1/devices", `{"fid":"t1","platform":"ios","version":"1.9.0","delivery":"device","topics":[{"topic":"news"}]}`, nil)
		require.Equal(t, 200, rr.Code)
		require.Equal(t, "topic", toDeviceResponse(t, rr.Body.String()).RequestedDelivery)
		targets, err := s.devices.TargetsForTopic(context.Background(), "news")
		require.Nil(t, err)
		require.Len(t, targets, 1)
	})
}

func TestServer_Devices_InvalidRequests(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		s := newTestServerWithDevices(t, newTestConfig(t, databaseURL))
		for _, body := range []string{
			`not json`,
			`{"platform":"ios","version":"1.9.0","topics":[]}`,                                          // No FID
			`{"fid":"t1","platform":"windows","version":"1.9.0","topics":[]}`,                           // Unknown platform
			`{"fid":"t1","platform":"ios","version":"1.9.0","topics":[{"topic":"a/b"}]}`,                // Invalid topic
			`{"fid":"t1","platform":"ios","version":"1.9.0","delivery":"pigeon","topics":[]}`,           // Invalid delivery
			`{"id":"x","fid":"t1","platform":"ios","version":"1.9.0","topics":[]}`,                      // Invalid ID
			`{"fid":"t 1","platform":"ios","version":"1.9.0","topics":[]}`,                              // Invalid FID
			`{"fid":"` + strings.Repeat("t", 513) + `","platform":"ios","version":"1.9.0","topics":[]}`, // FID too long; Postgres can't index ~2.7 KB
		} {
			rr := request(t, s, "POST", "/v1/devices", body, nil)
			require.Equal(t, 400, rr.Code, body)
			require.Equal(t, 40072, toHTTPError(t, rr.Body.String()).Code, body)
		}
	})
}

func TestServer_Devices_ConflictIfChangedSinceLookup(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		s := newTestServerWithDevices(t, newTestConfig(t, databaseURL))
		rr := request(t, s, "POST", "/v1/devices", `{"fid":"t1","platform":"ios","version":"1.9.0","topics":[{"topic":"alerts"}]}`, nil)
		require.Equal(t, 200, rr.Code)
		id := toDeviceResponse(t, rr.Body.String()).ID

		// Deleted since the lookup: no new row without the creation limits
		require.Nil(t, s.devices.Remove(id))
		_, err := s.saveDevice(&device.Device{FID: "t1", Platform: device.PlatformIOS, Delivery: device.DeliveryTopic}, id, "t1")
		require.ErrorIs(t, err, errHTTPConflictDeviceChanged)

		// FID taken by another registration since the lookup
		rr = request(t, s, "POST", "/v1/devices", `{"fid":"t2","platform":"ios","version":"1.9.0","topics":[{"topic":"alerts"}]}`, nil)
		require.Equal(t, 200, rr.Code)
		_, err = s.saveDevice(&device.Device{FID: "t2", Platform: device.PlatformIOS, Delivery: device.DeliveryTopic}, "", "")
		require.ErrorIs(t, err, errHTTPConflictDeviceChanged)
		count, err := s.devices.Count()
		require.Nil(t, err)
		require.Equal(t, 1, count)
	})
}

func TestServer_Devices_RegistrationMetrics(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		s := newTestServerWithDevices(t, newTestConfig(t, databaseURL))
		before := make(map[string]float64)
		results := []string{deviceRegistrationCreated, deviceRegistrationUpdated, deviceRegistrationFIDChanged, deviceRegistrationConflict, deviceRegistrationInvalid, deviceRegistrationLimited}
		for _, result := range results {
			before[result] = testutil.ToFloat64(metrics.FirebaseDeviceRegistrations.WithLabelValues(device.PlatformAndroid, result))
		}
		beforeUnknown := testutil.ToFloat64(metrics.FirebaseDeviceRegistrations.WithLabelValues(devicePlatformUnknown, deviceRegistrationInvalid))
		requireRegistrations := func(created, updated, fidChanged, conflict, invalid, limited float64) {
			t.Helper()
			for i, expected := range []float64{created, updated, fidChanged, conflict, invalid, limited} {
				actual := testutil.ToFloat64(metrics.FirebaseDeviceRegistrations.WithLabelValues(device.PlatformAndroid, results[i]))
				require.Equal(t, expected, actual-before[results[i]], results[i])
			}
		}

		// New device
		rr := request(t, s, "POST", "/v1/devices", `{"fid":"t1","platform":"android","version":"1.24.0","topics":[{"topic":"alerts"}]}`, nil)
		require.Equal(t, 200, rr.Code)
		id := toDeviceResponse(t, rr.Body.String()).ID
		requireRegistrations(1, 0, 0, 0, 0, 0)

		// Same device and FID, with and without its ID
		rr = request(t, s, "POST", "/v1/devices", `{"id":"`+id+`","fid":"t1","platform":"android","version":"1.24.0","topics":[]}`, nil)
		require.Equal(t, 200, rr.Code)
		rr = request(t, s, "POST", "/v1/devices", `{"fid":"t1","platform":"android","version":"1.24.0","topics":[]}`, nil)
		require.Equal(t, 200, rr.Code)
		requireRegistrations(1, 2, 0, 0, 0, 0)

		// Same device, new FID
		rr = request(t, s, "POST", "/v1/devices", `{"id":"`+id+`","fid":"t2","platform":"android","version":"1.24.0","topics":[]}`, nil)
		require.Equal(t, 200, rr.Code)
		requireRegistrations(1, 2, 1, 0, 0, 0)

		// Deleted since the lookup
		require.Nil(t, s.devices.Remove(id))
		_, err := s.saveDevice(&device.Device{FID: "t2", Platform: device.PlatformAndroid, Delivery: device.DeliveryTopic}, id, "t2")
		require.ErrorIs(t, err, errHTTPConflictDeviceChanged)
		requireRegistrations(1, 2, 1, 1, 0, 0)

		// Invalid: with a valid platform it is counted under it, else as unknown
		rr = request(t, s, "POST", "/v1/devices", `{"fid":"t 3","platform":"android","version":"1.24.0","topics":[]}`, nil)
		require.Equal(t, 400, rr.Code)
		rr = request(t, s, "POST", "/v1/devices", `not json`, nil)
		require.Equal(t, 400, rr.Code)
		rr = request(t, s, "POST", "/v1/devices", `{"fid":"t3","platform":"windows","version":"1.24.0","topics":[]}`, nil)
		require.Equal(t, 400, rr.Code)
		requireRegistrations(1, 2, 1, 1, 1, 0)
		require.Equal(t, float64(2), testutil.ToFloat64(metrics.FirebaseDeviceRegistrations.WithLabelValues(devicePlatformUnknown, deviceRegistrationInvalid))-beforeUnknown)

		// Limited: too many changes to one device, as when toggling the delivery setting quickly
		rr = request(t, s, "POST", "/v1/devices", `{"fid":"t4","platform":"android","version":"1.24.0","topics":[]}`, nil)
		require.Equal(t, 200, rr.Code)
		id = toDeviceResponse(t, rr.Body.String()).ID
		for i := 0; i < deviceChangeLimitBurst; i++ {
			rr = request(t, s, "POST", "/v1/devices", `{"id":"`+id+`","fid":"t4","platform":"android","version":"1.24.0","topics":[]}`, nil)
			require.Equal(t, 200, rr.Code)
		}
		rr = request(t, s, "POST", "/v1/devices", `{"id":"`+id+`","fid":"t4","platform":"android","version":"1.24.0","topics":[]}`, nil)
		require.Equal(t, 429, rr.Code)
		requireRegistrations(2, 2+deviceChangeLimitBurst, 1, 1, 1, 1)
	})
}

func TestServer_Devices_CountMetrics(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		conf := newTestConfig(t, databaseURL)
		conf.FirebaseDefaultDelivery = device.DeliveryDevice
		s := newTestServerWithDevices(t, conf)
		register := func(body string) string {
			t.Helper()
			rr := request(t, s, "POST", "/v1/devices", body, nil)
			require.Equal(t, 200, rr.Code)
			return toDeviceResponse(t, rr.Body.String()).ID
		}

		// iOS: one device that switched and gets messages to its FID; one that should have, and still gets them
		// on FCM topics, registered an hour ago and created two days ago
		register(`{"fid":"t1","platform":"ios","version":"1.9.0","delivery":"device","topics":[],"received":{"device":4}}`)
		stuck := register(`{"fid":"t2","platform":"ios","version":"1.9.0","topics":[],"received":{"topic":3}}`)
		setDeviceTimes(t, s, conf, stuck, 48*time.Hour, time.Hour)

		// Android: one that just registered and has not switched yet (not stuck), one on device delivery that
		// got nothing over FCM at all, and one last seen three days ago (not stuck: not active)
		register(`{"fid":"t3","platform":"android","version":"1.27.0","topics":[]}`)
		register(`{"fid":"t4","platform":"android","version":"1.27.0","delivery":"device","topics":[]}`)
		gone := register(`{"fid":"t5","platform":"android","version":"1.26.0","topics":[],"received":{"topic":1}}`)
		setDeviceTimes(t, s, conf, gone, 72*time.Hour, 72*time.Hour)

		s.execManager()
		require.Equal(t, float64(5), testutil.ToFloat64(metrics.Devices))
		requireGauges(t, metrics.DevicesByDelivery, map[string]float64{
			"ios/device/device":     1,
			"ios/device/topic":      1,
			"android/device/topic":  2,
			"android/device/device": 1,
		})
		requireGauges(t, metrics.DevicesDeliveryMismatch, map[string]float64{
			"ios/device/topic": 1,
		})
		requireGauges(t, metrics.DevicesReceived, map[string]float64{
			"ios/device/device":         1,
			"ios/topic/topic":           1,
			"android/topic/unreported":  1,
			"android/device/unreported": 1,
		})
		requireGauges(t, metrics.DevicesByVersion, map[string]float64{
			"ios/1.9.0":      2,
			"android/1.27.0": 2,
			"android/1.26.0": 1,
		})

		// The stuck device switches: it leaves the stuck gauge, and series without devices go away
		register(`{"id":"` + stuck + `","fid":"t2","platform":"ios","version":"1.9.0","delivery":"device","topics":[],"received":{"device":1}}`)
		s.execManager()
		requireGauges(t, metrics.DevicesDeliveryMismatch, map[string]float64{})
		requireGauges(t, metrics.DevicesReceived, map[string]float64{
			"ios/device/device":         2,
			"android/topic/unreported":  1,
			"android/device/unreported": 1,
		})
	})
}

func TestServer_Devices_RegistrationErrorMetric(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		// A registration the database fails is counted, or the apps would fall back to FCM topics unnoticed
		conf := newTestConfig(t, databaseURL)
		s := newTestServerWithDevices(t, conf)
		before := testutil.ToFloat64(metrics.FirebaseDeviceRegistrations.WithLabelValues(device.PlatformIOS, deviceRegistrationError))
		execDeviceQuery(t, s, conf, "DROP TABLE device_topic")
		execDeviceQuery(t, s, conf, "DROP TABLE device")
		rr := request(t, s, "POST", "/v1/devices", `{"fid":"t1","platform":"ios","version":"1.9.0","topics":[]}`, nil)
		require.Equal(t, 500, rr.Code)
		require.Equal(t, float64(1), testutil.ToFloat64(metrics.FirebaseDeviceRegistrations.WithLabelValues(device.PlatformIOS, deviceRegistrationError))-before)
	})
}

func TestServer_Devices_CountMetricsClearedOnLeadershipLoss(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		// A node that is no longer the leader must not keep exporting its last counts, or max() over the
		// nodes would keep counts that went down on the new leader
		s := newTestServerWithDevices(t, newTestConfig(t, databaseURL))
		b := &fakeCluster{}
		s.cluster = b
		rr := request(t, s, "POST", "/v1/devices", `{"fid":"t1","platform":"ios","version":"1.9.0","topics":[]}`, nil)
		require.Equal(t, 200, rr.Code)
		s.execManager()
		require.Equal(t, float64(1), testutil.ToFloat64(metrics.Devices))
		require.Equal(t, 1, testutil.CollectAndCount(metrics.DevicesByDelivery))

		b.setLeader(false)
		s.execManager()
		require.Equal(t, float64(0), testutil.ToFloat64(metrics.Devices))
		require.Equal(t, 0, testutil.CollectAndCount(metrics.DevicesByDelivery))
		require.Equal(t, 0, testutil.CollectAndCount(metrics.DevicesDeliveryMismatch))
		require.Equal(t, 0, testutil.CollectAndCount(metrics.DevicesReceived))
		require.Equal(t, 0, testutil.CollectAndCount(metrics.DevicesByVersion))
	})
}

func TestServer_Devices_VersionMetricCapped(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		// Anyone can register any version, so only the most common ones get their own series
		s := newTestServerWithDevices(t, newTestConfig(t, databaseURL))
		for i := 0; i < deviceVersionMetricMax+3; i++ {
			d := &device.Device{FID: "t" + strconv.Itoa(i), Platform: device.PlatformIOS, Version: "junk" + strconv.Itoa(i), RequestedDelivery: device.DeliveryTopic, Delivery: device.DeliveryTopic}
			_, _, err := s.devices.Create(d)
			require.Nil(t, err)
		}
		for i := 0; i < 2; i++ {
			d := &device.Device{FID: "common" + strconv.Itoa(i), Platform: device.PlatformIOS, Version: "1.9.0", RequestedDelivery: device.DeliveryTopic, Delivery: device.DeliveryTopic}
			_, _, err := s.devices.Create(d)
			require.Nil(t, err)
		}
		s.execManager()
		require.Equal(t, deviceVersionMetricMax+1, testutil.CollectAndCount(metrics.DevicesByVersion))
		require.Equal(t, float64(2), testutil.ToFloat64(metrics.DevicesByVersion.WithLabelValues(device.PlatformIOS, "1.9.0")))
		require.Equal(t, float64(4), testutil.ToFloat64(metrics.DevicesByVersion.WithLabelValues(device.PlatformIOS, deviceVersionMetricRest)))
	})
}

// requireGauges checks that the gauge has exactly the expected series, keyed by their label values joined with "/"
func requireGauges(t *testing.T, gauge *prometheus.GaugeVec, expected map[string]float64) {
	t.Helper()
	require.Equal(t, len(expected), testutil.CollectAndCount(gauge))
	for key, value := range expected {
		require.Equal(t, value, testutil.ToFloat64(gauge.WithLabelValues(strings.Split(key, "/")...)), key)
	}
}

func TestServer_Devices_TooManyTopics(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		s := newTestServerWithDevices(t, newTestConfig(t, databaseURL))
		topics := make([]string, 0)
		for i := 0; i < 101; i++ {
			topics = append(topics, `{"topic":"t`+util.RandomString(10)+`"}`)
		}
		rr := request(t, s, "POST", "/v1/devices", `{"fid":"t1","platform":"ios","version":"1.9.0","topics":[`+strings.Join(topics, ",")+`]}`, nil)
		require.Equal(t, 400, rr.Code)
		require.Equal(t, 40070, toHTTPError(t, rr.Body.String()).Code)
	})
}

func TestServer_Devices_RejectsUnreadableTopics(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		conf := newTestConfigWithAuthFile(t, databaseURL)
		conf.AuthDefault = user.PermissionDenyAll
		s := newTestServerWithDevices(t, conf)
		require.Nil(t, s.userManager.AddUser("phil", "phil", user.RoleUser, false, false))
		require.Nil(t, s.userManager.AllowAccess("phil", "private-alerts", user.PermissionReadWrite))
		require.Nil(t, s.userManager.AllowAccess(user.Everyone, "public", user.PermissionRead))

		// Logged in: own topic and public topic stored, the other one rejected
		rr := request(t, s, "POST", "/v1/devices", `{"fid":"t1","platform":"android","version":"1.24.0","topics":[{"topic":"private-alerts"},{"topic":"_secret"},{"topic":"public"}]}`, map[string]string{
			"Authorization": util.BasicAuth("phil", "phil"),
		})
		require.Equal(t, 200, rr.Code)
		resp := toDeviceResponse(t, rr.Body.String())
		require.Len(t, resp.Rejected, 1)
		require.Equal(t, "_secret", resp.Rejected[0].Topic)
		require.Equal(t, 40301, resp.Rejected[0].Code)

		// Anonymous: only the public topic
		rr = request(t, s, "POST", "/v1/devices", `{"fid":"t2","platform":"android","version":"1.24.0","topics":[{"topic":"private-alerts"},{"topic":"public"}]}`, nil)
		require.Equal(t, 200, rr.Code)
		resp = toDeviceResponse(t, rr.Body.String())
		require.Len(t, resp.Rejected, 1)
		require.Equal(t, "private-alerts", resp.Rejected[0].Topic)

		// Bad credentials fail the request instead of registering anonymously
		rr = request(t, s, "POST", "/v1/devices", `{"fid":"t3","platform":"android","version":"1.24.0","topics":[]}`, map[string]string{
			"Authorization": util.BasicAuth("phil", "wrong"),
		})
		require.Equal(t, 401, rr.Code)
	})
}

func TestServer_Devices_RegisterStoresUser(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		conf := newTestConfigWithAuthFile(t, databaseURL)
		s := newTestServerWithDevices(t, conf)
		require.Nil(t, s.userManager.AddUser("phil", "phil", user.RoleUser, false, false))
		u, err := s.userManager.User("phil")
		require.Nil(t, err)

		rr := request(t, s, "POST", "/v1/devices", `{"fid":"t1","platform":"ios","version":"1.9.0","delivery":"device","topics":[{"topic":"news"}]}`, map[string]string{
			"Authorization": util.BasicAuth("phil", "phil"),
		})
		require.Equal(t, 200, rr.Code)
		targets, err := s.devices.TargetsForTopic(context.Background(), "news")
		require.Nil(t, err)
		require.Len(t, targets, 1)
		require.Equal(t, u.ID, targets[0].UserID)
	})
}

func TestServer_Devices_Delete(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		conf := newTestConfig(t, databaseURL)
		s := newTestServerWithDevices(t, conf)
		rr := request(t, s, "POST", "/v1/devices", `{"fid":"t1","platform":"ios","version":"1.9.0","delivery":"device","topics":[{"topic":"news"}]}`, nil)
		require.Equal(t, 200, rr.Code)
		id := toDeviceResponse(t, rr.Body.String()).ID

		rr = request(t, s, "DELETE", "/v1/devices/"+id, "", nil)
		require.Equal(t, 200, rr.Code)
		targets, err := s.devices.TargetsForTopic(context.Background(), "news")
		require.Nil(t, err)
		require.Empty(t, targets)

		// Unknown IDs succeed too, and malformed ones are not routed
		rr = request(t, s, "DELETE", "/v1/devices/d_unknownunknownunknownunk", "", nil)
		require.Equal(t, 200, rr.Code)
		rr = request(t, s, "DELETE", "/v1/devices/nope", "", nil)
		require.Equal(t, 404, rr.Code)
	})
}

// newTestServerWithDevices returns a server with a device registry on its user database, without a
// Firebase key; auth is configured, since the registry lives in the user schema
func newTestServerWithDevices(t *testing.T, conf *Config) *Server {
	s := newTestServer(t, configureAuth(t, conf))
	if s.db != nil {
		s.devices = device.NewPostgresStore(s.db)
	} else {
		userDB, err := user.OpenSQLite(conf.AuthFile)
		require.Nil(t, err)
		t.Cleanup(func() { userDB.Close() })
		s.devices = device.NewSQLiteStore(userDB)
	}
	return s
}

// setDeviceTimes moves the device's creation and last registration into the past
func setDeviceTimes(t *testing.T, s *Server, conf *Config, id string, createdAgo, updatedAgo time.Duration) {
	now := time.Now()
	execDeviceQuery(t, s, conf, fmt.Sprintf("UPDATE device SET created_at = %d, updated_at = %d WHERE id = '%s'", now.Add(-createdAgo).Unix(), now.Add(-updatedAgo).Unix(), id))
}

// execDeviceQuery runs the query on the database that has the device tables
func execDeviceQuery(t *testing.T, s *Server, conf *Config, query string) {
	if s.db != nil {
		_, err := s.db.Exec(query)
		require.Nil(t, err)
		return
	}
	userDB, err := user.OpenSQLite(conf.AuthFile)
	require.Nil(t, err)
	defer userDB.Close()
	_, err = userDB.Exec(query)
	require.Nil(t, err)
}

// ageDevice sets the device's last registration to age ago
func ageDevice(t *testing.T, s *Server, conf *Config, id string, age time.Duration) {
	query := fmt.Sprintf("UPDATE device SET updated_at = %d WHERE id = '%s'", time.Now().Add(-age).Unix(), id)
	if s.db != nil {
		_, err := s.db.Exec(query)
		require.Nil(t, err)
		return
	}
	userDB, err := user.OpenSQLite(conf.AuthFile)
	require.Nil(t, err)
	defer userDB.Close()
	_, err = userDB.Exec(query)
	require.Nil(t, err)
}

func toDeviceResponse(t *testing.T, s string) *apiDeviceResponse {
	var resp apiDeviceResponse
	require.Nil(t, json.NewDecoder(strings.NewReader(s)).Decode(&resp))
	return &resp
}

func TestServer_Devices_CreateStore(t *testing.T) {
	conf := newTestConfigWithAuthFile(t, "")
	userDB, err := user.OpenSQLite(conf.AuthFile)
	require.Nil(t, err)
	t.Cleanup(func() { userDB.Close() })

	require.Nil(t, createDeviceStore(conf, nil, userDB)) // No Firebase, no registry
	conf.FirebaseKeyFile = "/does/not/matter.json"
	require.NotNil(t, createDeviceStore(conf, nil, userDB))
	require.Nil(t, createDeviceStore(conf, nil, nil)) // No user database: nowhere to keep devices
}

func TestServer_Devices_NewDeviceLimit(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		s := newTestServerWithDevices(t, newTestConfig(t, databaseURL))
		var first string
		for i := 0; i < deviceCreationLimitBurst; i++ {
			rr := request(t, s, "POST", "/v1/devices", `{"fid":"t`+strconv.Itoa(i)+`","platform":"ios","version":"1.9.0","topics":[]}`, nil)
			require.Equal(t, 200, rr.Code)
			if first == "" {
				first = toDeviceResponse(t, rr.Body.String()).ID
			}
		}

		// One more new device is too many, but an existing device can still update
		rr := request(t, s, "POST", "/v1/devices", `{"fid":"tx","platform":"ios","version":"1.9.0","topics":[]}`, nil)
		require.Equal(t, 429, rr.Code)
		require.Equal(t, 42912, toHTTPError(t, rr.Body.String()).Code)
		rr = request(t, s, "POST", "/v1/devices", `{"id":"`+first+`","fid":"t0","platform":"ios","version":"1.9.1","topics":[]}`, nil)
		require.Equal(t, 200, rr.Code)
	})
}

func TestServer_Devices_ChangeLimit(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		s := newTestServerWithDevices(t, newTestConfig(t, databaseURL))
		rr := request(t, s, "POST", "/v1/devices", `{"fid":"t1","platform":"ios","version":"1.9.0","topics":[]}`, nil)
		require.Equal(t, 200, rr.Code)
		id := toDeviceResponse(t, rr.Body.String()).ID
		for i := 0; i < deviceChangeLimitBurst; i++ {
			rr = request(t, s, "POST", "/v1/devices", `{"id":"`+id+`","fid":"t1","platform":"ios","version":"1.9.0","topics":[]}`, nil)
			require.Equal(t, 200, rr.Code)
		}

		// The same device, found by its FID instead of its ID, is over the limit
		rr = request(t, s, "POST", "/v1/devices", `{"fid":"t1","platform":"ios","version":"1.9.0","topics":[]}`, nil)
		require.Equal(t, 429, rr.Code)
		require.Equal(t, 42913, toHTTPError(t, rr.Body.String()).Code)

		// Another device is not affected
		rr = request(t, s, "POST", "/v1/devices", `{"fid":"t2","platform":"ios","version":"1.9.0","topics":[]}`, nil)
		require.Equal(t, 200, rr.Code)
	})
}

func TestServer_Devices_CountGauge(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		// There is no cap on the registry; the manager exports its size, so an alert can catch it growing
		s := newTestServerWithDevices(t, newTestConfig(t, databaseURL))
		for _, fid := range []string{"t1", "t2", "t3"} {
			rr := request(t, s, "POST", "/v1/devices", `{"fid":"`+fid+`","platform":"ios","version":"1.9.0","topics":[]}`, nil)
			require.Equal(t, 200, rr.Code)
		}
		s.execManager()
		require.Equal(t, float64(3), testutil.ToFloat64(metrics.Devices))
	})
}

func TestServer_Devices_PruneExpiredTopicDelivery(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		conf := newTestConfig(t, databaseURL)
		s := newTestServerWithDevices(t, conf)
		rr := request(t, s, "POST", "/v1/devices", `{"fid":"t1","platform":"ios","version":"1.9.0","topics":[{"topic":"news"}]}`, nil)
		require.Equal(t, 200, rr.Code)
		id := toDeviceResponse(t, rr.Body.String()).ID

		// Not refreshed for longer than the expiry: the manager deletes it
		s.execManager()
		existing, _, err := s.devices.Lookup(id, "")
		require.Nil(t, err)
		require.Equal(t, id, existing)
		ageDevice(t, s, conf, id, deviceTopicDeliveryExpiry+time.Hour)
		s.execManager()
		existing, _, err = s.devices.Lookup(id, "")
		require.Nil(t, err)
		require.Empty(t, existing)
	})
}

func TestServer_Devices_NewDeviceNetworkLimit(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		// Every /64 is its own visitor (the default prefix), but one /48 shares a larger limit
		s := newTestServerWithDevices(t, newTestConfig(t, databaseURL))
		fromNetwork := func(prefix string, i int) func(r *http.Request) {
			return func(r *http.Request) {
				r.RemoteAddr = fmt.Sprintf("[%s:%x::1]:1234", prefix, i)
			}
		}
		for i := 0; i < deviceCreationNetworkIPv6LimitBurst; i++ {
			rr := request(t, s, "POST", "/v1/devices", `{"fid":"t`+strconv.Itoa(i)+`","platform":"ios","version":"1.9.0","topics":[]}`, nil, fromNetwork("2001:db8:1", i))
			require.Equal(t, 200, rr.Code)
		}
		rr := request(t, s, "POST", "/v1/devices", `{"fid":"tx","platform":"ios","version":"1.9.0","topics":[]}`, nil, fromNetwork("2001:db8:1", 999))
		require.Equal(t, 429, rr.Code)
		require.Equal(t, 42912, toHTTPError(t, rr.Body.String()).Code)

		// Another /48 is not affected
		rr = request(t, s, "POST", "/v1/devices", `{"fid":"ty","platform":"ios","version":"1.9.0","topics":[]}`, nil, fromNetwork("2001:db8:2", 1))
		require.Equal(t, 200, rr.Code)
	})
}

func TestServer_Devices_StoresReceivedCounts(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		conf := newTestConfig(t, databaseURL)
		s := newTestServerWithDevices(t, conf)
		rr := request(t, s, "POST", "/v1/devices", `{"fid":"t1","platform":"android","version":"1.26.0","topics":[{"topic":"news"}],"received":{"topic":1,"device":-2}}`, nil)
		require.Equal(t, 200, rr.Code)
		id := toDeviceResponse(t, rr.Body.String()).ID
		require.Equal(t, device.Received{Topic: 1}, deviceReceived(t, s, conf, id)) // Negative counts are stored as 0
	})
}

func deviceReceived(t *testing.T, s *Server, conf *Config, id string) device.Received {
	query := fmt.Sprintf("SELECT received_topic, received_device FROM device WHERE id = '%s'", id)
	userDB := s.db
	if userDB == nil {
		var err error
		userDB, err = user.OpenSQLite(conf.AuthFile)
		require.Nil(t, err)
		defer userDB.Close()
	}
	var r device.Received
	require.Nil(t, userDB.QueryRow(query).Scan(&r.Topic, &r.Device))
	return r
}
