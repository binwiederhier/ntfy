//go:build !nofirebase

package firebase

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	fbapp "firebase.google.com/go/v4"
	"firebase.google.com/go/v4/messaging"
	"github.com/stretchr/testify/require"
	"google.golang.org/api/option"
)

func TestSender_ClassifiesErrors(t *testing.T) {
	tests := []struct {
		name      string
		status    int
		errorCode string
		message   string
		result    string
	}{
		{"ok", http.StatusOK, "", "", ResultOK},
		{"unregistered", http.StatusNotFound, "UNREGISTERED", "Requested entity was not found.", ResultUnregistered},
		{"invalid installation id", http.StatusBadRequest, "INVALID_ARGUMENT", "The installation ID is not a valid FCM installation ID", ResultInvalidArgument},
		{"invalid registration token", http.StatusBadRequest, "INVALID_ARGUMENT", "The registration token is not a valid FCM registration token", ResultInvalidArgument},
		{"invalid payload", http.StatusBadRequest, "INVALID_ARGUMENT", "Message is too big", ResultInvalidArgument},
		{"sender id mismatch", http.StatusForbidden, "SENDER_ID_MISMATCH", "SenderId mismatch", ResultSenderIDMismatch},
		{"project quota", http.StatusTooManyRequests, "QUOTA_EXCEEDED", "Quota exceeded for quota metric 'Send requests'", ResultQuotaExceeded},
		{"device quota", http.StatusTooManyRequests, "QUOTA_EXCEEDED", "Message rate exceeded for this device", ResultQuotaExceeded},
		{"apns auth", http.StatusUnauthorized, "THIRD_PARTY_AUTH_ERROR", "Auth error from APNS or Web Push Service", ResultThirdPartyAuth},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sender := newTestFCMSender(t, tt.status, tt.errorCode, tt.message)
			result, err := sender.Send(&messaging.Message{
				Fid: "fid1",
			})
			require.Equal(t, tt.result, result)
			require.Equal(t, tt.result == ResultOK, err == nil)
		})
	}
}

func TestSender_TimesOut(t *testing.T) {
	stall := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-stall
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() {
		close(stall)
	})
	sender := newTestFCMSenderWithURL(t, server.URL)
	sender.timeout = 200 * time.Millisecond

	start := time.Now()
	result, err := sender.Send(&messaging.Message{
		Fid: "fid1",
	})
	require.NotNil(t, err)
	require.Equal(t, ResultTimeout, result)
	require.Less(t, time.Since(start), 5*time.Second)
}

// newTestFCMSender returns a deviceSender talking to a fake FCM endpoint that always answers with the given error
func newTestFCMSender(t *testing.T, status int, errorCode, message string) *deviceSender {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if status == http.StatusOK {
			fmt.Fprint(w, `{"name":"projects/test/messages/1"}`)
			return
		}
		fmt.Fprintf(w, `{"error":{"code":%d,"message":%q,"details":[{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":%q}]}}`, status, message, errorCode)
	}))
	t.Cleanup(server.Close)
	return newTestFCMSenderWithURL(t, server.URL)
}

// newTestFCMSenderWithURL returns a deviceSender talking to the FCM endpoint at the given URL
func newTestFCMSenderWithURL(t *testing.T, url string) *deviceSender {
	conf := &fbapp.Config{
		ProjectID: "test",
	}
	app, err := fbapp.NewApp(context.Background(), conf, option.WithEndpoint(url), option.WithoutAuthentication())
	require.Nil(t, err)
	client, err := app.Messaging(context.Background())
	require.Nil(t, err)
	return &deviceSender{
		client:  client,
		timeout: sendTimeout,
	}
}
