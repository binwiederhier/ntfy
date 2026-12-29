package fcm

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"heckel.io/ntfy/v2/fcm/fcmtest"
)

func TestClient_Send(t *testing.T) {
	server, client := newTestClient(t)
	err := client.Send(context.Background(), &Message{
		Topic: "mytopic",
		Data: map[string]string{
			"event":   "message",
			"message": "hi <there>",
		},
		Android: &AndroidConfig{
			Priority: "high",
		},
	})
	require.Nil(t, err)
	requests := server.Requests()
	require.Equal(t, 1, len(requests))
	require.Equal(t, http.MethodPost, requests[0].Method)
	require.Equal(t, "/v1/projects/test/messages:send", requests[0].Path)
	require.Equal(t, "Bearer token-1", requests[0].Header.Get("Authorization"))
	require.Equal(t, "application/json", requests[0].Header.Get("Content-Type"))
	require.Equal(t, "2", requests[0].Header.Get("X-Goog-Api-Format-Version")) // Error responses with FCM error codes
	require.Equal(t, `{"message":{"topic":"mytopic","data":{"event":"message","message":"hi \u003cthere\u003e"},"android":{"priority":"high"}}}`, requests[0].Body)
}

func TestClient_Validate(t *testing.T) {
	server, client := newTestClient(t)
	err := client.Validate(context.Background(), &Message{
		Data: map[string]string{
			"event": "message",
		},
		FID: "fid1",
	})
	require.Nil(t, err)
	requests := server.Requests()
	require.Equal(t, 1, len(requests))
	require.Equal(t, "/v1/projects/test/messages:send", requests[0].Path)
	require.Equal(t, `{"validate_only":true,"message":{"data":{"event":"message"},"fid":"fid1"}}`, requests[0].Body)
}

func TestClient_Send_Errors(t *testing.T) {
	fcmError := `{"error":{"code":%d,"message":%q,"status":%q,"details":[{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":%q}]}}`
	tests := []struct {
		name       string
		status     int
		retryAfter string
		body       string
		code       string
		message    string
	}{
		{
			name:    "unregistered",
			status:  http.StatusNotFound,
			body:    fmt.Sprintf(fcmError, 404, "Requested entity was not found.", "NOT_FOUND", "UNREGISTERED"),
			code:    CodeUnregistered,
			message: "Requested entity was not found.",
		},
		{
			name:    "invalid argument",
			status:  http.StatusBadRequest,
			body:    fmt.Sprintf(fcmError, 400, "The registration token is not a valid FCM registration token", "INVALID_ARGUMENT", "INVALID_ARGUMENT"),
			code:    CodeInvalidArgument,
			message: "The registration token is not a valid FCM registration token",
		},
		{
			name:    "sender ID mismatch",
			status:  http.StatusForbidden,
			body:    fmt.Sprintf(fcmError, 403, "SenderId mismatch", "PERMISSION_DENIED", "SENDER_ID_MISMATCH"),
			code:    CodeSenderIDMismatch,
			message: "SenderId mismatch",
		},
		{
			name:       "quota exceeded",
			status:     http.StatusTooManyRequests,
			retryAfter: "60",
			body:       fmt.Sprintf(fcmError, 429, "Quota exceeded for quota metric 'Send requests'", "RESOURCE_EXHAUSTED", "QUOTA_EXCEEDED"),
			code:       CodeQuotaExceeded,
			message:    "Quota exceeded for quota metric 'Send requests'",
		},
		{
			name:    "overloaded, a 429 without an FCM error code",
			status:  http.StatusTooManyRequests,
			body:    `{"error":{"code":429,"message":"Resource has been exhausted (e.g. check quota).","status":"RESOURCE_EXHAUSTED"}}`,
			code:    "",
			message: "Resource has been exhausted (e.g. check quota).",
		},
		{
			name:    "internal",
			status:  http.StatusInternalServerError,
			body:    fmt.Sprintf(fcmError, 500, "Internal error encountered.", "INTERNAL", "INTERNAL"),
			code:    CodeInternal,
			message: "Internal error encountered.",
		},
		{
			name:    "third party auth",
			status:  http.StatusUnauthorized,
			body:    fmt.Sprintf(fcmError, 401, "Auth error from APNS or Web Push Service", "UNAUTHENTICATED", "THIRD_PARTY_AUTH_ERROR"),
			code:    CodeThirdPartyAuthError,
			message: "Auth error from APNS or Web Push Service",
		},
		{
			name:   "other details first",
			status: http.StatusBadRequest,
			body: `{"error":{"code":400,"message":"Invalid JSON payload","status":"INVALID_ARGUMENT","details":[` +
				`{"@type":"type.googleapis.com/google.rpc.BadRequest","fieldViolations":[{"field":"message.data"}]},` +
				`{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":"INVALID_ARGUMENT"}]}}`,
			code:    CodeInvalidArgument,
			message: "Invalid JSON payload",
		},
		{
			name:    "not JSON",
			status:  http.StatusBadGateway,
			body:    "<html>Bad gateway</html>",
			code:    "",
			message: "unexpected http response with status: 502\n<html>Bad gateway</html>",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server, client := newTestClient(t)
			server.Handle(func(w http.ResponseWriter, r *http.Request) {
				if tt.retryAfter != "" {
					w.Header().Set("Retry-After", tt.retryAfter)
				}
				w.WriteHeader(tt.status)
				fmt.Fprint(w, tt.body)
			})
			err := client.Send(context.Background(), &Message{
				FID: "fid1",
			})
			var fcmErr *Error
			require.ErrorAs(t, err, &fcmErr)
			require.Equal(t, tt.status, fcmErr.HTTPStatus)
			require.Equal(t, tt.code, fcmErr.Code)
			require.Equal(t, tt.message, fcmErr.Message)
			require.Equal(t, tt.message, err.Error())
			require.Equal(t, tt.retryAfter, fcmErr.RetryAfter)
			require.Equal(t, tt.body, fcmErr.Body)
			require.Equal(t, 1, len(server.Requests())) // None of them is retried
		})
	}
}

func TestClient_Send_RetriesUnavailable(t *testing.T) {
	server, client := newTestClient(t)
	var failures atomic.Int64
	failures.Store(2)
	server.Handle(func(w http.ResponseWriter, r *http.Request) {
		if failures.Add(-1) >= 0 {
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprint(w, `{"error":{"code":503,"message":"The service is currently unavailable.","status":"UNAVAILABLE"}}`)
			return
		}
		fmt.Fprint(w, `{"name":"projects/test/messages/1"}`)
	})
	require.Nil(t, client.Send(context.Background(), &Message{
		Topic: "mytopic",
	}))
	require.Equal(t, 3, len(server.Requests()))

	// Still unavailable after the retries
	failures.Store(100)
	err := client.Send(context.Background(), &Message{
		Topic: "mytopic",
	})
	var fcmErr *Error
	require.ErrorAs(t, err, &fcmErr)
	require.Equal(t, http.StatusServiceUnavailable, fcmErr.HTTPStatus)
	require.Equal(t, "The service is currently unavailable.", fcmErr.Message)
	require.Equal(t, 3+1+maxRetries, len(server.Requests()))
	require.Equal(t, 1, server.TokenRequests())
}

func TestClient_Send_RetriesNetworkErrors(t *testing.T) {
	server, client := newTestClient(t)
	var failures atomic.Int64
	failures.Store(2)
	server.Handle(func(w http.ResponseWriter, r *http.Request) {
		if failures.Add(-1) >= 0 {
			conn, _, err := w.(http.Hijacker).Hijack()
			require.Nil(t, err)
			conn.Close()
			return
		}
		fmt.Fprint(w, `{"name":"projects/test/messages/1"}`)
	})
	require.Nil(t, client.Send(context.Background(), &Message{
		Topic: "mytopic",
	}))
	require.Equal(t, 3, len(server.Requests()))

	// Still failing after the retries: not an error response of FCM
	failures.Store(100)
	err := client.Send(context.Background(), &Message{
		Topic: "mytopic",
	})
	require.NotNil(t, err)
	var fcmErr *Error
	require.False(t, errors.As(err, &fcmErr))
	require.Equal(t, 3+1+maxRetries, len(server.Requests()))
}

func TestClient_Send_RetryDelays(t *testing.T) {
	_, client := newTestClient(t)
	client.backoff = time.Second
	header := func(retryAfter string) http.Header {
		h := make(http.Header)
		if retryAfter != "" {
			h.Set("Retry-After", retryAfter)
		}
		return h
	}
	tests := []struct {
		retries    int
		retryAfter string
		delay      time.Duration
		retry      bool
	}{
		{ // The delays of the Firebase Admin SDK
			retries:    0,
			retryAfter: "",
			delay:      0,
			retry:      true,
		},
		{
			retries:    1,
			retryAfter: "",
			delay:      time.Second,
			retry:      true,
		},
		{
			retries:    2,
			retryAfter: "",
			delay:      2 * time.Second,
			retry:      true,
		},
		{
			retries:    3,
			retryAfter: "",
			delay:      4 * time.Second,
			retry:      true,
		},
		{
			retries:    4,
			retryAfter: "",
			delay:      0,
			retry:      false,
		},
		{ // FCM asks for more than the backoff
			retries:    0,
			retryAfter: "3",
			delay:      3 * time.Second,
			retry:      true,
		},
		{
			retries:    3,
			retryAfter: "3",
			delay:      4 * time.Second,
			retry:      true,
		},
		{
			retries:    0,
			retryAfter: "120",
			delay:      2 * time.Minute,
			retry:      true,
		},
		{ // Too long to wait for
			retries:    0,
			retryAfter: "121",
			delay:      0,
			retry:      false,
		},
		{
			retries:    0,
			retryAfter: "9223372036854775807", // More seconds than a duration can hold
			delay:      0,
			retry:      false,
		},
		{
			retries:    1,
			retryAfter: "-5",
			delay:      time.Second,
			retry:      true,
		},
		{
			retries:    0,
			retryAfter: "soon",
			delay:      0,
			retry:      true,
		},
		{
			retries:    0,
			retryAfter: time.Now().Add(time.Hour).UTC().Format(http.TimeFormat),
			delay:      0,
			retry:      false,
		},
	}
	for _, tt := range tests {
		delay, retry := client.retryDelay(tt.retries, header(tt.retryAfter))
		name := fmt.Sprintf("retries %d, Retry-After %q", tt.retries, tt.retryAfter)
		require.Equal(t, tt.retry, retry, name)
		require.Equal(t, tt.delay, delay, name)
	}
	delay, retry := client.retryDelay(0, header(time.Now().Add(30*time.Second).UTC().Format(http.TimeFormat)))
	require.True(t, retry)
	require.InDelta(t, 30*time.Second, delay, float64(2*time.Second))
}

func TestClient_Send_WaitsForRetryAfter(t *testing.T) {
	server, client := newTestClient(t)
	var failures atomic.Int64
	failures.Store(1)
	server.Handle(func(w http.ResponseWriter, r *http.Request) {
		if failures.Add(-1) >= 0 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		fmt.Fprint(w, `{"name":"projects/test/messages/1"}`)
	})
	start := time.Now()
	require.Nil(t, client.Send(context.Background(), &Message{
		Topic: "mytopic",
	}))
	require.GreaterOrEqual(t, time.Since(start), time.Second)
	require.Equal(t, 2, len(server.Requests()))
}

func TestClient_Send_ContextDeadline(t *testing.T) {
	server, client := newTestClient(t)
	_, err := client.tokens.Token(context.Background()) // Getting the token is not what is timed here
	require.Nil(t, err)
	stall := make(chan struct{})
	t.Cleanup(func() {
		close(stall)
	})
	server.Handle(func(w http.ResponseWriter, r *http.Request) {
		<-stall
	})
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	err = client.Send(ctx, &Message{
		Topic: "mytopic",
	})
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Less(t, time.Since(start), 5*time.Second)
	require.Equal(t, 1, len(server.Requests())) // Not retried once the time is up
}

func TestClient_Send_ContextDeadlineWhileWaitingToRetry(t *testing.T) {
	server, client := newTestClient(t)
	_, err := client.tokens.Token(context.Background()) // Getting the token is not what is timed here
	require.Nil(t, err)
	client.backoff = time.Minute
	server.Handle(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	err = client.Send(ctx, &Message{
		Topic: "mytopic",
	})
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Less(t, time.Since(start), 5*time.Second)
	require.Equal(t, 2, len(server.Requests())) // The first retry is immediate
}

func TestClient_Send_ErrorWithNullDetail(t *testing.T) {
	server, client := newTestClient(t)
	server.Handle(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"error":{"code":400,"message":"Bad","details":[null,{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":"INVALID_ARGUMENT"}]}}`)
	})
	err := client.Send(context.Background(), &Message{
		FID: "fid1",
	})
	var fcmErr *Error
	require.ErrorAs(t, err, &fcmErr)
	require.Equal(t, CodeInvalidArgument, fcmErr.Code)
}

func TestClient_Send_ErrorResponseWinsOverContext(t *testing.T) {
	// FCM's answer arrives just as the time is up: it is still FCM's answer, e.g. that a device is gone
	server, client := newTestClient(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	client.http.Transport = &cancelingTransport{
		transport: client.http.Transport,
		cancel:    cancel,
	}
	server.Handle(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"error":{"code":404,"message":"NotRegistered","details":[{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":"UNREGISTERED"}]}}`)
	})
	err := client.Send(ctx, &Message{
		FID: "fid1",
	})
	var fcmErr *Error
	require.ErrorAs(t, err, &fcmErr)
	require.Equal(t, CodeUnregistered, fcmErr.Code)
}

func TestClient_Send_RequestTimeout(t *testing.T) {
	server, client := newTestClient(t)
	_, err := client.tokens.Token(context.Background()) // Getting the token is not what is timed here
	require.Nil(t, err)
	client.http.Timeout = 100 * time.Millisecond
	stall := make(chan struct{})
	t.Cleanup(func() {
		close(stall)
	})
	server.Handle(func(w http.ResponseWriter, r *http.Request) {
		<-stall
	})
	start := time.Now()
	err = client.Send(context.Background(), &Message{
		Topic: "mytopic",
	})
	require.NotNil(t, err)
	require.Less(t, time.Since(start), 5*time.Second)
	require.Equal(t, 1+maxRetries, len(server.Requests())) // A stalled send without a deadline ends, too
}

func TestClient_Send_RejectedTokenIsReplaced(t *testing.T) {
	server, client := newTestClient(t)
	respond := func(status int, body string) {
		server.Handle(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
			fmt.Fprint(w, body)
		})
	}
	m := &Message{
		Topic: "mytopic",
	}

	// FCM does not accept the token anymore, e.g. because it was revoked: the next send gets a new one
	respond(http.StatusUnauthorized, `{"error":{"code":401,"message":"Request had invalid authentication credentials.","status":"UNAUTHENTICATED"}}`)
	require.NotNil(t, client.Send(context.Background(), m))
	require.Equal(t, 1, len(server.Requests()))
	server.Handle(nil)
	require.Nil(t, client.Send(context.Background(), m))
	require.Equal(t, 2, server.TokenRequests())

	// A 401 about APNs is not about our token
	respond(http.StatusUnauthorized, `{"error":{"code":401,"message":"Auth error from APNS or Web Push Service","details":[{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":"THIRD_PARTY_AUTH_ERROR"}]}}`)
	require.NotNil(t, client.Send(context.Background(), m))
	server.Handle(nil)
	require.Nil(t, client.Send(context.Background(), m))
	require.Equal(t, 2, server.TokenRequests())
}

func TestClient_Send_TokenError(t *testing.T) {
	server, client := newTestClient(t)
	server.FailTokens(http.StatusInternalServerError)
	err := client.Send(context.Background(), &Message{
		Topic: "mytopic",
	})
	require.NotNil(t, err)
	require.Contains(t, err.Error(), "Token endpoint is down")
	require.Equal(t, 0, len(server.Requests()))
	require.Equal(t, 1, server.TokenRequests()) // Not retried: the token source decides when to ask again

	server.FailTokens(0)
	endTokenPause(client.tokens)
	require.Nil(t, client.Send(context.Background(), &Message{
		Topic: "mytopic",
	}))
	require.Equal(t, 1, len(server.Requests()))
}

func TestClient_Send_RefreshesExpiringToken(t *testing.T) {
	server, client := newTestClient(t)
	server.SetTokenLifetime(tokenRefreshBefore - time.Minute) // Always close to its expiry
	require.Eventually(t, func() bool {
		require.Nil(t, client.Send(context.Background(), &Message{
			Topic: "mytopic",
		}))
		requests := server.Requests()
		return requests[len(requests)-1].Header.Get("Authorization") == "Bearer token-3"
	}, 5*time.Second, 5*time.Millisecond)
	require.Equal(t, "Bearer token-1", server.Requests()[0].Header.Get("Authorization"))
}

func TestClient_Send_InvalidMessage(t *testing.T) {
	server, client := newTestClient(t)
	messages := []*Message{
		nil,
		{},
		{
			Topic: "mytopic",
			FID:   "fid1",
		},
		{
			Topic: "my topic",
		},
		{
			Topic: "my/topic",
		},
	}
	for _, m := range messages {
		require.NotNil(t, client.Send(context.Background(), m))
		require.NotNil(t, client.Validate(context.Background(), m))
	}
	for _, topic := range []string{"mytopic", "~control", "~poll", "my-topic_1", "a.b%c"} {
		require.Nil(t, client.Send(context.Background(), &Message{
			Topic: topic,
		}))
	}
	require.Equal(t, 5, len(server.Requests()))
}

func TestClient_Send_ReusesConnections(t *testing.T) {
	server, client := newTestClient(t)
	for i := 0; i < 20; i++ {
		require.Nil(t, client.Send(context.Background(), &Message{
			Topic: "mytopic",
		}))
	}
	server.Handle(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound) // Error responses must not cost a connection either
		fmt.Fprint(w, `{"error":{"code":404,"message":"Requested entity was not found."}}`)
	})
	for i := 0; i < 20; i++ {
		require.NotNil(t, client.Send(context.Background(), &Message{
			Topic: "mytopic",
		}))
	}
	require.Equal(t, 40, len(server.Requests()))
	require.Equal(t, 1, server.Connections()) // Including the token request

	// Concurrent sends open more connections, and keep them for the sends that follow
	send := func(n int) {
		var wg sync.WaitGroup
		for i := 0; i < n; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				require.NotNil(t, client.Send(context.Background(), &Message{
					Topic: "mytopic",
				}))
			}()
		}
		wg.Wait()
	}
	send(50)
	connections := server.Connections()
	require.LessOrEqual(t, connections, 50)
	for i := 0; i < 10; i++ {
		send(connections)
	}
	require.LessOrEqual(t, server.Connections(), connections+5)
}

func TestNewClient(t *testing.T) {
	server := fcmtest.NewServer(t)
	client, err := NewClient(server.KeyFile)
	require.Nil(t, err)
	require.Equal(t, "https://fcm.googleapis.com/v1/projects/test/messages:send", client.url)

	client, err = NewClient(server.KeyFile, WithEndpoint("http://127.0.0.1:1234/v1"))
	require.Nil(t, err)
	require.Equal(t, "http://127.0.0.1:1234/v1/projects/test/messages:send", client.url)

	_, err = NewClient(filepath.Join(t.TempDir(), "does-not-exist.json"))
	require.NotNil(t, err)
}

// newTestClient returns a fake FCM server and a client for it, which retries without waiting
func newTestClient(t *testing.T) (*fcmtest.Server, *Client) {
	server := fcmtest.NewServer(t)
	client, err := NewClient(server.KeyFile, WithEndpoint(server.URL))
	require.Nil(t, err)
	client.backoff = time.Millisecond
	return server, client
}

// cancelingTransport cancels a context once a response was read in full
type cancelingTransport struct {
	transport http.RoundTripper
	cancel    context.CancelFunc
}

func (t *cancelingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := t.transport.RoundTrip(r)
	if err != nil || r.Method != http.MethodPost || r.URL.Path == "/token" {
		return resp, err
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		return nil, err
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))
	t.cancel()
	return resp, nil
}
