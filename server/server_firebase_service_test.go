//go:build !nofirebase

package server

import (
	"errors"
	"fmt"
	"net/netip"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"heckel.io/ntfy/v2/device"
	"heckel.io/ntfy/v2/firebase"
	"heckel.io/ntfy/v2/firebase/fcm/messaging"
	"heckel.io/ntfy/v2/user"
	"heckel.io/ntfy/v2/util"
)

// testFirebaseDeviceSender records the device sends; the firebase package tests the results
type testFirebaseDeviceSender struct {
	results  map[string]string // Result by FID, ResultOK if not set
	probes   map[string]string // Results of Validate by FID (ResultOK by default)
	messages []*messaging.Message
	mu       sync.Mutex
}

func (s *testFirebaseDeviceSender) Validate(m *messaging.Message) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if result, ok := s.probes[m.Fid]; ok {
		return result, errors.New(result)
	}
	return firebase.ResultOK, nil
}

func (s *testFirebaseDeviceSender) SetProbeResult(fid, result string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.probes == nil {
		s.probes = make(map[string]string)
	}
	s.probes[fid] = result
}

func (s *testFirebaseDeviceSender) Send(m *messaging.Message) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.messages = append(s.messages, m)
	if result, ok := s.results[m.Fid]; ok {
		return result, errors.New(result)
	}
	return firebase.ResultOK, nil
}

func (s *testFirebaseDeviceSender) SetResult(fid, result string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.results == nil {
		s.results = make(map[string]string)
	}
	s.results[fid] = result
}

func (s *testFirebaseDeviceSender) FIDs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	fids := make([]string, 0, len(s.messages))
	for _, m := range s.messages {
		fids = append(fids, m.Fid)
	}
	sort.Strings(fids)
	return fids
}

func (s *testFirebaseDeviceSender) Messages() []*messaging.Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append(make([]*messaging.Message, 0), s.messages...)
}

func TestFirebaseService_SendsToDevices(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		conf := newTestConfigWithAuthFile(t, databaseURL)
		conf.AuthDefault = user.PermissionDenyAll
		s, sender := newTestServerWithFirebaseService(t, conf)
		require.Nil(t, s.userManager.AddUser("phil", "phil", user.RoleUser, false, false))
		require.Nil(t, s.userManager.AllowAccess("phil", "private-alerts", user.PermissionReadWrite))
		require.Nil(t, s.userManager.AllowAccess(user.Everyone, "public", user.PermissionReadWrite))
		phil, err := s.userManager.User("phil")
		require.Nil(t, err)

		registerTestDevice(t, s, "ios-anon", "", device.DeliveryDevice, "public", "private-alerts")
		registerTestDevice(t, s, "ios-phil", phil.ID, device.DeliveryDevice, "private-alerts")
		registerTestDevice(t, s, "ios-topic", "", device.DeliveryTopic, "public") // Still on FCM topics

		// Public topic: only devices that left their FCM topics get device sends
		rr := request(t, s, "PUT", "/public", "hi everyone", nil)
		require.Equal(t, 200, rr.Code)
		waitFor(t, func() bool {
			return len(sender.FIDs()) == 1
		})
		time.Sleep(100 * time.Millisecond)
		require.Equal(t, []string{"ios-anon"}, sender.FIDs())

		// Protected topic: only the device of a user who can read it, with the full content
		rr = request(t, s, "PUT", "/private-alerts", "door opened", map[string]string{
			"Authorization": util.BasicAuth("phil", "phil"),
		})
		require.Equal(t, 200, rr.Code)
		waitFor(t, func() bool {
			return len(sender.FIDs()) == 2
		})
		require.Equal(t, []string{"ios-anon", "ios-phil"}, sender.FIDs())
		var ios *messaging.Message
		for _, m := range sender.Messages() {
			if m.Fid == "ios-phil" {
				ios = m
			}
		}
		require.Equal(t, "door opened", ios.APNS.Payload.Aps.Alert.Body)
	})
}

func TestFirebaseService_DeletedUserIsAnonymous(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		conf := newTestConfigWithAuthFile(t, databaseURL)
		conf.AuthDefault = user.PermissionDenyAll
		s, sender := newTestServerWithFirebaseService(t, conf)
		require.Nil(t, s.userManager.AddUser("phil", "phil", user.RoleUser, false, false))
		require.Nil(t, s.userManager.AllowAccess("phil", "private-alerts", user.PermissionReadWrite))
		require.Nil(t, s.userManager.AllowAccess(user.Everyone, "private-alerts", user.PermissionWrite))
		require.Nil(t, s.userManager.AllowAccess(user.Everyone, "public", user.PermissionReadWrite))
		phil, err := s.userManager.User("phil")
		require.Nil(t, err)
		registerTestDevice(t, s, "ios-phil", phil.ID, device.DeliveryDevice, "private-alerts", "public")
		require.Nil(t, s.userManager.MarkUserRemoved(phil)) // Deleted, but the row stays for a while

		rr := request(t, s, "PUT", "/private-alerts", "door opened", nil)
		require.Equal(t, 200, rr.Code)
		rr = request(t, s, "PUT", "/public", "hi everyone", nil)
		require.Equal(t, 200, rr.Code)
		waitFor(t, func() bool {
			return len(sender.FIDs()) >= 1
		})
		time.Sleep(200 * time.Millisecond)
		messages := sender.Messages()
		require.Len(t, messages, 1) // Only what everyone can read
		require.Equal(t, "hi everyone", messages[0].APNS.Payload.Aps.Alert.Body)
	})
}

func TestFirebaseService_NoFirebaseNoDeviceSend(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		s, sender := newTestServerWithFirebaseService(t, newTestConfigWithAuthFile(t, databaseURL))
		registerTestDevice(t, s, "ios1", "", device.DeliveryDevice, "mytopic")
		rr := request(t, s, "PUT", "/mytopic", "not to firebase", map[string]string{
			"Firebase": "no",
		})
		require.Equal(t, 200, rr.Code)
		rr = request(t, s, "PUT", "/mytopic", "to firebase", nil)
		require.Equal(t, 200, rr.Code)
		waitFor(t, func() bool {
			return len(sender.Messages()) == 1
		})
		time.Sleep(100 * time.Millisecond)
		messages := sender.Messages()
		require.Len(t, messages, 1)
		require.Equal(t, "to firebase", messages[0].APNS.Payload.Aps.Alert.Body)
	})
}

func TestFirebaseService_ManagerProbesStaleDevices(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		conf := newTestConfigWithAuthFile(t, databaseURL)
		s, sender := newTestServerWithFirebaseService(t, conf)
		registerTestDevice(t, s, "alive", "", device.DeliveryDevice, "mytopic")
		registerTestDevice(t, s, "uninstalled", "", device.DeliveryDevice, "mytopic")
		sender.SetProbeResult("uninstalled", firebase.ResultUnregistered)
		for _, fid := range []string{"alive", "uninstalled"} {
			id, _, err := s.devices.Lookup("", fid)
			require.Nil(t, err)
			ageDevice(t, s, conf, id, deviceDeliveryProbeAfter+time.Hour)
		}

		// Devices on device delivery don't simply expire (their app may not have been opened), they are probed
		s.execManager()
		waitFor(t, func() bool {
			count, err := s.devices.Count()
			return err == nil && count == 1
		})
		id, _, err := s.devices.Lookup("", "alive")
		require.Nil(t, err)
		require.NotEmpty(t, id)
	})
}

// newTestServerWithFirebaseService returns a server with a device registry and device delivery, sending to a fake
func TestFirebaseService_PausedPublisherNoDeviceSends(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		s, sender := newTestServerWithFirebaseService(t, newTestConfigWithAuthFile(t, databaseURL))
		registerTestDevice(t, s, "ios1", "", device.DeliveryDevice, "mytopic")

		// FCM reported the quota exceeded for this publisher's sends: device sends pause too, like topic sends
		s.visitor(netip.MustParseAddr("9.9.9.9"), nil).FirebaseTemporarilyDeny()
		rr := request(t, s, "PUT", "/mytopic", "paused", nil)
		require.Equal(t, 200, rr.Code)
		time.Sleep(200 * time.Millisecond)
		require.Empty(t, sender.FIDs())
	})
}

func TestFirebaseService_QuotaExceededPausesPublisher(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		s, sender := newTestServerWithFirebaseService(t, newTestConfigWithAuthFile(t, databaseURL))
		registerTestDevice(t, s, "ios1", "", device.DeliveryDevice, "mytopic")
		sender.SetResult("ios1", firebase.ResultQuotaExceeded)

		// A device send that FCM answers with quota exceeded pauses the publisher's Firebase sends
		rr := request(t, s, "PUT", "/mytopic", "too much", nil)
		require.Equal(t, 200, rr.Code)
		v := s.visitor(netip.MustParseAddr("9.9.9.9"), nil)
		waitFor(t, func() bool {
			return !v.FirebaseAllowed()
		})
	})
}

func TestFirebaseService_SendBudgetFollowsTier(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		conf := newTestConfigWithAuthFile(t, databaseURL)
		conf.VisitorMessageDailyLimit = 1
		s, sender := newTestServerWithFirebaseService(t, conf)
		require.Nil(t, s.userManager.AddTier(&user.Tier{
			ID:                    "ti_123",
			Code:                  "pro",
			MessageLimit:          2,
			MessageExpiryDuration: time.Hour,
		}))
		require.Nil(t, s.userManager.AddUser("phil", "phil", user.RoleUser, false, false))
		require.Nil(t, s.userManager.ChangeTier("phil", "pro"))
		require.Nil(t, s.userManager.AllowAccess(user.Everyone, "mytopic", user.PermissionReadWrite))
		devices := deviceSendLimitFactor + 1
		for i := 0; i < devices; i++ {
			registerTestDevice(t, s, fmt.Sprintf("ios%d", i), "", device.DeliveryDevice, "mytopic")
		}

		// One message a day is a budget of deviceSendLimitFactor sends: too few for the topic's devices
		rr := request(t, s, "PUT", "/mytopic", "anonymous", nil)
		require.Equal(t, 200, rr.Code)
		time.Sleep(200 * time.Millisecond)
		require.Empty(t, sender.FIDs())

		// The tier's two messages a day are enough
		rr = request(t, s, "PUT", "/mytopic", "pro", map[string]string{
			"Authorization": util.BasicAuth("phil", "phil"),
		})
		require.Equal(t, 200, rr.Code)
		waitFor(t, func() bool {
			return len(sender.FIDs()) == devices
		})
	})
}

func TestFirebaseService_TermsOverdue(t *testing.T) {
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

func newTestServerWithFirebaseService(t *testing.T, conf *Config) (*Server, *testFirebaseDeviceSender) {
	s := newTestServerWithDevices(t, conf)
	sender := &testFirebaseDeviceSender{}
	s.firebase = firebase.NewService(sender, s.devices, s.userManager, conf.BaseURL)
	t.Cleanup(s.firebase.Close)
	return s, sender
}

func registerTestDevice(t *testing.T, s *Server, fid, userID, delivery string, topics ...string) {
	_, _, err := s.devices.Create(&device.Device{
		FID:               fid,
		Platform:          device.PlatformIOS,
		UserID:            userID,
		RequestedDelivery: delivery,
		Delivery:          delivery,
		Topics:            topics,
	})
	require.Nil(t, err)
}
