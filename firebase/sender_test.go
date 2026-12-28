//go:build !nofirebase

package firebase

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	fbapp "firebase.google.com/go/v4"
	"firebase.google.com/go/v4/messaging"
	"github.com/stretchr/testify/require"
	"google.golang.org/api/option"
	"heckel.io/ntfy/v2/device"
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

// TestSender_RequestsGolden pins the exact bytes of every request sent to FCM for a device: the body of a send and
// of a dry run for every kind of message on both platforms. The golden file was captured from the Firebase Admin
// SDK (v4.23.0), so the requests stay what FCM got from it. To accept an intended change, run with
// NTFY_UPDATE_GOLDEN=1 and review the diff of the golden file.
func TestSender_RequestsGolden(t *testing.T) {
	var request, body string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		require.Nil(t, err)
		request = fmt.Sprintf("%s %s %s", r.Method, r.URL.RequestURI(), r.Header.Get("Content-Type"))
		body = string(b)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"name":"projects/test/messages/1"}`)
	}))
	t.Cleanup(server.Close)
	sender := newTestFCMSenderWithURL(t, server.URL)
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
			require.Equal(t, "POST /projects/test/messages:send application/json", request, key)
			actual[key+"/send"] = goldenBody(body)
			result, err = sender.Validate(withFID(fbm, "fid-golden"))
			require.Nil(t, err, key)
			require.Equal(t, ResultOK, result, key)
			require.Equal(t, "POST /projects/test/messages:send application/json", request, key)
			actual[key+"/validate"] = goldenBody(body)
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
