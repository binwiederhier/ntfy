//go:build !nofirebase

package firebase

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"heckel.io/ntfy/v2/device"
	"heckel.io/ntfy/v2/fcm"
	"heckel.io/ntfy/v2/fcm/fcmtest"
)

const (
	requestsGoldenFile = "testdata/device_requests.golden.json"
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
		{"apns auth, old code", http.StatusUnauthorized, "APNS_AUTH_ERROR", "Auth error from APNS or Web Push Service", ResultThirdPartyAuth},
		{"unavailable", http.StatusServiceUnavailable, "UNAVAILABLE", "The service is currently unavailable.", ResultUnavailable},
		{"internal", http.StatusInternalServerError, "INTERNAL", "Internal error encountered.", ResultInternal},
		{"not found without an FCM error code", http.StatusNotFound, "", "Requested entity was not found.", ResultOther},
		{"overloaded, a 429 without an FCM error code", http.StatusTooManyRequests, "", "Resource has been exhausted (e.g. check quota).", ResultOther},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server, sender := newTestFCMSender(t)
			server.Handle(func(w http.ResponseWriter, r *http.Request) {
				if tt.status == http.StatusOK {
					fmt.Fprint(w, `{"name":"projects/test/messages/1"}`)
					return
				}
				w.WriteHeader(tt.status)
				if tt.errorCode == "" {
					fmt.Fprintf(w, `{"error":{"code":%d,"message":%q}}`, tt.status, tt.message)
					return
				}
				fmt.Fprintf(w, `{"error":{"code":%d,"message":%q,"details":[{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":%q}]}}`, tt.status, tt.message, tt.errorCode)
			})
			result, err := sender.Send(&fcm.Message{
				FID: "fid1",
			})
			require.Equal(t, tt.result, result)
			require.Equal(t, tt.result == ResultOK, err == nil)
		})
	}
}

func TestSender_TimesOut(t *testing.T) {
	stall := make(chan struct{})
	server, sender := newTestFCMSender(t)
	t.Cleanup(func() {
		close(stall)
	})
	server.Handle(func(w http.ResponseWriter, r *http.Request) {
		<-stall
	})
	sender.timeout = 200 * time.Millisecond

	start := time.Now()
	result, err := sender.Send(&fcm.Message{
		FID: "fid1",
	})
	require.NotNil(t, err)
	require.Equal(t, ResultTimeout, result)
	require.Less(t, time.Since(start), 5*time.Second)
}

// TestSender_RequestsGolden pins the exact bytes of every request sent to FCM for a device: the body of a send and
// of a dry run for every kind of message on both platforms. The golden file was captured from the Firebase Admin
// SDK (v4.23.0), so the requests stay what FCM got from it. To accept an intended change, run with
// NTFY_UPDATE_GOLDEN=1 and review the diff of the golden file.
func TestSender_RequestsGolden(t *testing.T) {
	server, sender := newTestFCMSender(t)
	lastBody := func() string {
		requests := server.Requests()
		last := requests[len(requests)-1]
		require.Equal(t, "POST /v1/projects/test/messages:send application/json", fmt.Sprintf("%s %s %s", last.Method, last.Path, last.Header.Get("Content-Type")))
		return last.Body
	}
	actual := make(map[string]string)
	for name, m := range goldenMessages() {
		for _, platform := range []string{device.PlatformAndroid, device.PlatformIOS} {
			fbm, err := toDeviceMessage(m, platform, testBaseURL)
			if err != nil {
				continue
			}
			key := fmt.Sprintf("%s/%s", name, platform)
			result, err := sender.Send(withFID(fbm, "fid-golden"))
			require.Nil(t, err, key)
			require.Equal(t, ResultOK, result, key)
			actual[key+"/send"] = goldenBody(lastBody())
			result, err = sender.Validate(withFID(fbm, "fid-golden"))
			require.Nil(t, err, key)
			require.Equal(t, ResultOK, result, key)
			actual[key+"/validate"] = goldenBody(lastBody())
		}
	}
	b, err := json.MarshalIndent(actual, "", "  ")
	require.Nil(t, err)
	if os.Getenv("NTFY_UPDATE_GOLDEN") != "" {
		require.Nil(t, os.MkdirAll(filepath.Dir(requestsGoldenFile), 0755))
		require.Nil(t, os.WriteFile(requestsGoldenFile, append(b, '\n'), 0644))
	}
	expected, err := os.ReadFile(requestsGoldenFile)
	require.Nil(t, err)
	require.Equal(t, strings.TrimSpace(string(expected)), string(b))
}

// goldenBody returns the request body itself, or its hash if it is long, to keep the golden file small
func goldenBody(body string) string {
	if len(body) <= 1500 {
		return body
	}
	return fmt.Sprintf("%d bytes, sha256 %x", len(body), sha256.Sum256([]byte(body)))
}

// newTestFCMSender returns a fake FCM server, and a deviceSender talking to it
func newTestFCMSender(t *testing.T) (*fcmtest.Server, *deviceSender) {
	server := fcmtest.NewServer(t)
	client, err := fcm.NewClient(server.KeyFile, fcm.WithEndpoint(server.URL))
	require.Nil(t, err)
	sender := &deviceSender{
		client:  client,
		timeout: sendTimeout,
	}
	return server, sender
}
