//go:build !nofirebase

package server

import (
	"sort"
	"sync"
	"testing"
	"time"

	"firebase.google.com/go/v4/messaging"
	"github.com/stretchr/testify/require"
	"heckel.io/ntfy/v2/device"
	"heckel.io/ntfy/v2/firebase"
	"heckel.io/ntfy/v2/user"
	"heckel.io/ntfy/v2/util"
)

// testFirebaseTokenSender records the token sends; the firebase package tests the results
type testFirebaseTokenSender struct {
	messages []*messaging.Message
	mu       sync.Mutex
}

func (s *testFirebaseTokenSender) Send(m *messaging.Message) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.messages = append(s.messages, m)
	return firebase.ResultOK, nil
}

func (s *testFirebaseTokenSender) Tokens() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	tokens := make([]string, 0, len(s.messages))
	for _, m := range s.messages {
		tokens = append(tokens, m.Token)
	}
	sort.Strings(tokens)
	return tokens
}

func (s *testFirebaseTokenSender) Messages() []*messaging.Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append(make([]*messaging.Message, 0), s.messages...)
}

func TestFirebaseFanout_SendsToDevices(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		conf := newTestConfigWithAuthFile(t, databaseURL)
		conf.AuthDefault = user.PermissionDenyAll
		s, sender := newTestServerWithFanout(t, conf)
		require.Nil(t, s.userManager.AddUser("phil", "phil", user.RoleUser, false))
		require.Nil(t, s.userManager.AllowAccess("phil", "_phil", user.PermissionReadWrite))
		require.Nil(t, s.userManager.AllowAccess(user.Everyone, "public", user.PermissionReadWrite))
		phil, err := s.userManager.User("phil")
		require.Nil(t, err)

		registerTestDevice(t, s, "ios-anon", "", device.DeliveryToken, "public", "_phil")
		registerTestDevice(t, s, "ios-phil", phil.ID, device.DeliveryToken, "_phil")
		registerTestDevice(t, s, "ios-topic", "", device.DeliveryTopic, "public") // Still on FCM topics

		// Public topic: only devices that left their FCM topics get token sends
		rr := request(t, s, "PUT", "/public", "hi everyone", nil)
		require.Equal(t, 200, rr.Code)
		waitFor(t, func() bool {
			return len(sender.Tokens()) == 1
		})
		time.Sleep(100 * time.Millisecond)
		require.Equal(t, []string{"ios-anon"}, sender.Tokens())

		// Protected topic: only the device of a user who can read it, with the full content
		rr = request(t, s, "PUT", "/_phil", "door opened", map[string]string{
			"Authorization": util.BasicAuth("phil", "phil"),
		})
		require.Equal(t, 200, rr.Code)
		waitFor(t, func() bool {
			return len(sender.Tokens()) == 2
		})
		require.Equal(t, []string{"ios-anon", "ios-phil"}, sender.Tokens())
		var ios *messaging.Message
		for _, m := range sender.Messages() {
			if m.Token == "ios-phil" {
				ios = m
			}
		}
		require.Equal(t, "door opened", ios.APNS.Payload.Aps.Alert.Body)
	})
}

func TestFirebaseFanout_NoFirebaseNoTokenSend(t *testing.T) {
	forEachBackend(t, func(t *testing.T, databaseURL string) {
		s, sender := newTestServerWithFanout(t, newTestConfigWithAuthFile(t, databaseURL))
		registerTestDevice(t, s, "ios1", "", device.DeliveryToken, "mytopic")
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

// newTestServerWithFanout returns a server with a device registry and token delivery, sending to a fake
func newTestServerWithFanout(t *testing.T, conf *Config) (*Server, *testFirebaseTokenSender) {
	s := newTestServerWithDevices(t, conf)
	sender := &testFirebaseTokenSender{}
	s.firebaseFanout = firebase.NewFanout(sender, s.devices, s.userManager, conf.BaseURL)
	t.Cleanup(s.firebaseFanout.Close)
	return s, sender
}

func registerTestDevice(t *testing.T, s *Server, token, userID, delivery string, topics ...string) {
	_, _, err := s.devices.Register(&device.Device{
		FCMToken:          token,
		Platform:          device.PlatformIOS,
		UserID:            userID,
		RequestedDelivery: delivery,
		Delivery:          delivery,
		Topics:            topics,
	})
	require.Nil(t, err)
}
