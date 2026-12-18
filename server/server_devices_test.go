package server

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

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
		targets, err := s.devices.TargetsForTopic("news")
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

		targets, err := s.devices.TargetsForTopic("news")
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
		targets, err := s.devices.TargetsForTopic("news")
		require.Nil(t, err)
		require.Empty(t, targets)

		// The app reports FID: from now on it gets FID sends
		rr = request(t, s, "POST", "/v1/devices", `{"id":"`+resp.ID+`","fid":"t1","platform":"ios","version":"1.9.0","delivery":"device","topics":[{"topic":"news"}]}`, nil)
		require.Equal(t, 200, rr.Code)
		require.Equal(t, "device", toDeviceResponse(t, rr.Body.String()).RequestedDelivery)
		targets, err = s.devices.TargetsForTopic("news")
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
		targets, err := s.devices.TargetsForTopic("news")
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
		results := []string{deviceRegistrationCreated, deviceRegistrationUpdated, deviceRegistrationFIDChanged, deviceRegistrationConflict}
		for _, result := range results {
			before[result] = testutil.ToFloat64(metrics.FirebaseDeviceRegistrations.WithLabelValues(device.PlatformAndroid, result))
		}
		requireRegistrations := func(created, updated, fidChanged, conflict float64) {
			t.Helper()
			for i, expected := range []float64{created, updated, fidChanged, conflict} {
				actual := testutil.ToFloat64(metrics.FirebaseDeviceRegistrations.WithLabelValues(device.PlatformAndroid, results[i]))
				require.Equal(t, expected, actual-before[results[i]], results[i])
			}
		}

		// New device
		rr := request(t, s, "POST", "/v1/devices", `{"fid":"t1","platform":"android","version":"1.24.0","topics":[{"topic":"alerts"}]}`, nil)
		require.Equal(t, 200, rr.Code)
		id := toDeviceResponse(t, rr.Body.String()).ID
		requireRegistrations(1, 0, 0, 0)

		// Same device and FID, with and without its ID
		rr = request(t, s, "POST", "/v1/devices", `{"id":"`+id+`","fid":"t1","platform":"android","version":"1.24.0","topics":[]}`, nil)
		require.Equal(t, 200, rr.Code)
		rr = request(t, s, "POST", "/v1/devices", `{"fid":"t1","platform":"android","version":"1.24.0","topics":[]}`, nil)
		require.Equal(t, 200, rr.Code)
		requireRegistrations(1, 2, 0, 0)

		// Same device, new FID
		rr = request(t, s, "POST", "/v1/devices", `{"id":"`+id+`","fid":"t2","platform":"android","version":"1.24.0","topics":[]}`, nil)
		require.Equal(t, 200, rr.Code)
		requireRegistrations(1, 2, 1, 0)

		// Deleted since the lookup
		require.Nil(t, s.devices.Remove(id))
		_, err := s.saveDevice(&device.Device{FID: "t2", Platform: device.PlatformAndroid, Delivery: device.DeliveryTopic}, id, "t2")
		require.ErrorIs(t, err, errHTTPConflictDeviceChanged)
		requireRegistrations(1, 2, 1, 1)
	})
}

func TestServer_Devices_CountMetrics(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		conf := newTestConfig(t, databaseURL)
		conf.FirebaseDefaultDelivery = device.DeliveryDevice
		s := newTestServerWithDevices(t, conf)
		rr := request(t, s, "POST", "/v1/devices", `{"fid":"t1","platform":"ios","version":"1.9.0","topics":[]}`, nil)
		require.Equal(t, 200, rr.Code)
		id := toDeviceResponse(t, rr.Body.String()).ID
		rr = request(t, s, "POST", "/v1/devices", `{"fid":"t2","platform":"ios","version":"1.9.0","topics":[]}`, nil)
		require.Equal(t, 200, rr.Code)
		rr = request(t, s, "POST", "/v1/devices", `{"fid":"t3","platform":"android","version":"1.24.0","delivery":"device","topics":[]}`, nil)
		require.Equal(t, 200, rr.Code)

		// The manager's count is the gauge, and its sum the registry size
		s.execManager()
		require.Equal(t, int64(3), s.devicesCount.Load())
		require.Equal(t, 2, testutil.CollectAndCount(metrics.FirebaseDevices))
		require.Equal(t, float64(2), testutil.ToFloat64(metrics.FirebaseDevices.WithLabelValues(device.PlatformIOS, device.DeliveryDevice, device.DeliveryTopic)))
		require.Equal(t, float64(1), testutil.ToFloat64(metrics.FirebaseDevices.WithLabelValues(device.PlatformAndroid, device.DeliveryDevice, device.DeliveryDevice)))

		// A device that switched moves to another series, and a series without devices goes away
		require.Nil(t, s.devices.Remove(id))
		rr = request(t, s, "POST", "/v1/devices", `{"fid":"t2","platform":"ios","version":"1.9.0","delivery":"device","topics":[]}`, nil)
		require.Equal(t, 200, rr.Code)
		s.execManager()
		require.Equal(t, int64(2), s.devicesCount.Load())
		require.Equal(t, 2, testutil.CollectAndCount(metrics.FirebaseDevices))
		require.Equal(t, float64(1), testutil.ToFloat64(metrics.FirebaseDevices.WithLabelValues(device.PlatformIOS, device.DeliveryDevice, device.DeliveryDevice)))
		require.Equal(t, float64(1), testutil.ToFloat64(metrics.FirebaseDevices.WithLabelValues(device.PlatformAndroid, device.DeliveryDevice, device.DeliveryDevice)))
	})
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
		require.Nil(t, s.userManager.AddUser("phil", "phil", user.RoleUser, false))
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
		require.Nil(t, s.userManager.AddUser("phil", "phil", user.RoleUser, false))
		u, err := s.userManager.User("phil")
		require.Nil(t, err)

		rr := request(t, s, "POST", "/v1/devices", `{"fid":"t1","platform":"ios","version":"1.9.0","delivery":"device","topics":[{"topic":"news"}]}`, map[string]string{
			"Authorization": util.BasicAuth("phil", "phil"),
		})
		require.Equal(t, 200, rr.Code)
		targets, err := s.devices.TargetsForTopic("news")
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
		targets, err := s.devices.TargetsForTopic("news")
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

func TestServer_Devices_RegistryFull(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		s := newTestServerWithDevices(t, newTestConfig(t, databaseURL))
		rr := request(t, s, "POST", "/v1/devices", `{"fid":"t1","platform":"ios","version":"1.9.0","topics":[]}`, nil)
		require.Equal(t, 200, rr.Code)
		id := toDeviceResponse(t, rr.Body.String()).ID

		// The manager keeps the count
		s.execManager()
		require.Equal(t, int64(1), s.devicesCount.Load())

		// A full registry refuses new devices, but not updates
		s.devicesCount.Store(deviceRegistryLimit)
		rr = request(t, s, "POST", "/v1/devices", `{"fid":"t2","platform":"ios","version":"1.9.0","topics":[]}`, nil)
		require.Equal(t, 507, rr.Code)
		require.Equal(t, 50702, toHTTPError(t, rr.Body.String()).Code)
		rr = request(t, s, "POST", "/v1/devices", `{"id":"`+id+`","fid":"t1","platform":"ios","version":"1.9.1","topics":[]}`, nil)
		require.Equal(t, 200, rr.Code)
	})
}
