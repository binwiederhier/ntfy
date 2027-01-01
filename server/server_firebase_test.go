//go:build !nofirebase

package server

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"heckel.io/ntfy/v2/firebase"
	"heckel.io/ntfy/v2/limit"
	"heckel.io/ntfy/v2/model"
	"heckel.io/ntfy/v2/user"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"heckel.io/ntfy/v2/firebase/fcm"
	"heckel.io/ntfy/v2/firebase/fcm/fcmtest"
	"heckel.io/ntfy/v2/firebase/fcm/messaging"
)

const (
	firebaseRequestsGoldenFile = "testdata/firebase_requests.golden.json"
)

type testAuther struct {
	Allow bool
}

var _ user.Auther = (*testAuther)(nil)

func (t testAuther) Authenticate(_, _ string) (*user.User, error) {
	return nil, errors.New("not used")
}

func (t testAuther) Authorize(_ *user.User, _ string, _ user.Permission) error {
	if t.Allow {
		return nil
	}
	return errors.New("unauthorized")
}

type testFirebaseSender struct {
	allowed  int
	messages []*messaging.Message
	mu       sync.Mutex
}

func newTestFirebaseSender(allowed int) *testFirebaseSender {
	return &testFirebaseSender{
		allowed:  allowed,
		messages: make([]*messaging.Message, 0),
	}
}

func (s *testFirebaseSender) Send(m *messaging.Message) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.messages)+1 > s.allowed {
		return errFirebaseQuotaExceeded
	}
	s.messages = append(s.messages, m)
	return nil
}

func (s *testFirebaseSender) Messages() []*messaging.Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append(make([]*messaging.Message, 0), s.messages...)
}

func TestToFirebaseMessage_Keepalive(t *testing.T) {
	m := model.NewKeepaliveMessage("mytopic")
	fbm, err := toFirebaseMessage(m, nil)
	require.Nil(t, err)
	require.Equal(t, "mytopic", fbm.Topic)
	require.Nil(t, fbm.Android)
	require.Equal(t, &messaging.APNSConfig{
		Headers: map[string]string{
			"apns-push-type": "background",
			"apns-priority":  "5",
		},
		Payload: &messaging.APNSPayload{
			Aps: &messaging.Aps{
				ContentAvailable: true,
			},
			CustomData: map[string]any{
				"id":    m.ID,
				"time":  fmt.Sprintf("%d", m.Time),
				"event": m.Event,
				"topic": m.Topic,
			},
		},
	}, fbm.APNS)
	require.Equal(t, map[string]string{
		"id":    m.ID,
		"time":  fmt.Sprintf("%d", m.Time),
		"event": m.Event,
		"topic": m.Topic,
	}, fbm.Data)
}

func TestToFirebaseMessage_Open(t *testing.T) {
	m := model.NewOpenMessage("mytopic")
	fbm, err := toFirebaseMessage(m, nil)
	require.Nil(t, err)
	require.Equal(t, "mytopic", fbm.Topic)
	require.Nil(t, fbm.Android)
	require.Equal(t, &messaging.APNSConfig{
		Headers: map[string]string{
			"apns-push-type": "background",
			"apns-priority":  "5",
		},
		Payload: &messaging.APNSPayload{
			Aps: &messaging.Aps{
				ContentAvailable: true,
			},
			CustomData: map[string]any{
				"id":    m.ID,
				"time":  fmt.Sprintf("%d", m.Time),
				"event": m.Event,
				"topic": m.Topic,
			},
		},
	}, fbm.APNS)
	require.Equal(t, map[string]string{
		"id":    m.ID,
		"time":  fmt.Sprintf("%d", m.Time),
		"event": m.Event,
		"topic": m.Topic,
	}, fbm.Data)
}

func TestToFirebaseMessage_Message_Normal_Allowed(t *testing.T) {
	m := model.NewDefaultMessage("mytopic", "this is a message")
	m.Priority = 4
	m.Tags = []string{"tag 1", "tag2"}
	m.Click = "https://google.com"
	m.Icon = "https://ntfy.sh/static/img/ntfy.png"
	m.Title = "some title"
	m.Actions = []*model.Action{
		{
			ID:     "123",
			Action: "view",
			Label:  "Open page",
			Clear:  true,
			URL:    "https://ntfy.sh",
		},
		{
			ID:     "456",
			Action: "http",
			Label:  "Close door",
			URL:    "https://door.com/close",
			Method: "PUT",
			Headers: map[string]string{
				"really": "yes",
			},
		},
	}
	m.Attachment = &model.Attachment{
		Name:    "some file.jpg",
		Type:    "image/jpeg",
		Size:    12345,
		Expires: 98765543,
		URL:     "https://example.com/file.jpg",
	}
	fbm, err := toFirebaseMessage(m, &testAuther{Allow: true})
	require.Nil(t, err)
	require.Equal(t, "mytopic", fbm.Topic)
	require.Equal(t, &messaging.AndroidConfig{
		Priority: "high",
	}, fbm.Android)
	require.Equal(t, &messaging.APNSConfig{
		Headers: map[string]string{
			"apns-collapse-id": firebase.APNSCollapseID(m),
		},
		Payload: &messaging.APNSPayload{
			Aps: &messaging.Aps{
				MutableContent: true,
				Sound:          "default",
				Alert: &messaging.ApsAlert{
					Title: "some title",
					Body:  "this is a message",
				},
			},
			CustomData: map[string]any{
				"id":                 m.ID,
				"time":               fmt.Sprintf("%d", m.Time),
				"event":              "message",
				"topic":              "mytopic",
				"sequence_id":        "",
				"priority":           "4",
				"tags":               strings.Join(m.Tags, ","),
				"click":              "https://google.com",
				"icon":               "https://ntfy.sh/static/img/ntfy.png",
				"title":              "some title",
				"message":            "this is a message",
				"actions":            `[{"id":"123","action":"view","label":"Open page","clear":true,"url":"https://ntfy.sh"},{"id":"456","action":"http","label":"Close door","clear":false,"url":"https://door.com/close","method":"PUT","headers":{"really":"yes"}}]`,
				"content_type":       "",
				"encoding":           "",
				"attachment_name":    "some file.jpg",
				"attachment_type":    "image/jpeg",
				"attachment_size":    "12345",
				"attachment_expires": "98765543",
				"attachment_url":     "https://example.com/file.jpg",
			},
		},
	}, fbm.APNS)
	require.Equal(t, map[string]string{
		"id":                 m.ID,
		"time":               fmt.Sprintf("%d", m.Time),
		"event":              "message",
		"topic":              "mytopic",
		"sequence_id":        "",
		"priority":           "4",
		"tags":               strings.Join(m.Tags, ","),
		"click":              "https://google.com",
		"icon":               "https://ntfy.sh/static/img/ntfy.png",
		"title":              "some title",
		"message":            "this is a message",
		"actions":            `[{"id":"123","action":"view","label":"Open page","clear":true,"url":"https://ntfy.sh"},{"id":"456","action":"http","label":"Close door","clear":false,"url":"https://door.com/close","method":"PUT","headers":{"really":"yes"}}]`,
		"content_type":       "",
		"encoding":           "",
		"attachment_name":    "some file.jpg",
		"attachment_type":    "image/jpeg",
		"attachment_size":    "12345",
		"attachment_expires": "98765543",
		"attachment_url":     "https://example.com/file.jpg",
	}, fbm.Data)
}

func TestToFirebaseMessage_Message_Critical_Allowed(t *testing.T) {
	m := model.NewDefaultMessage("mytopic", "this is a critical message")
	m.Priority = 5
	m.Title = "critical title"

	fbm, err := toFirebaseMessage(m, &testAuther{Allow: true})
	require.Nil(t, err)
	require.Equal(t, "mytopic", fbm.Topic)
	require.Equal(t, &messaging.AndroidConfig{
		Priority: "high",
	}, fbm.Android)
	require.Equal(t, &messaging.APNSConfig{
		Payload: &messaging.APNSPayload{
			Aps: &messaging.Aps{
				MutableContent: true,
				CriticalSound: &messaging.CriticalSound{
					Critical: true,
					Name:     "default",
					Volume:   1.0,
				},
				Alert: &messaging.ApsAlert{
					Title: "critical title",
					Body:  "this is a critical message",
				},
			},
			CustomData: map[string]any{
				"id":           m.ID,
				"time":         fmt.Sprintf("%d", m.Time),
				"event":        "message",
				"topic":        "mytopic",
				"sequence_id":  "",
				"priority":     "5",
				"tags":         "",
				"click":        "",
				"icon":         "",
				"title":        "critical title",
				"message":      "this is a critical message",
				"content_type": "",
				"encoding":     "",
			},
		},
	}, fbm.APNS)
}

func TestToFirebaseMessage_Message_Normal_Not_Allowed(t *testing.T) {
	m := model.NewDefaultMessage("mytopic", "this is a message")
	m.Priority = 5
	fbm, err := toFirebaseMessage(m, &testAuther{Allow: false}) // Not allowed!
	require.Nil(t, err)
	require.Equal(t, "mytopic", fbm.Topic)
	require.Equal(t, &messaging.AndroidConfig{
		Priority: "high",
	}, fbm.Android)
	require.Equal(t, "New message", fbm.Data["message"])
	require.Equal(t, "5", fbm.Data["priority"])
	require.Equal(t, map[string]string{
		"id":           m.ID,
		"time":         fmt.Sprintf("%d", m.Time),
		"event":        "poll_request",
		"topic":        "mytopic",
		"sequence_id":  "",
		"message":      "New message",
		"title":        "",
		"tags":         "",
		"click":        "",
		"icon":         "",
		"priority":     "5",
		"encoding":     "",
		"content_type": "",
		"poll_id":      m.ID,
	}, fbm.Data)
	require.Equal(t, "", fbm.APNS.Payload.Aps.Alert.Title)
	require.Equal(t, "New message", fbm.APNS.Payload.Aps.Alert.Body)
}

func TestToFirebaseMessage_PollRequest(t *testing.T) {
	m := model.NewPollRequestMessage("mytopic", "fOv6k1QbCzo6")
	fbm, err := toFirebaseMessage(m, nil)
	require.Nil(t, err)
	require.Equal(t, "mytopic", fbm.Topic)
	require.Nil(t, fbm.Android)
	require.Equal(t, &messaging.APNSConfig{
		Headers: map[string]string{
			"apns-collapse-id": firebase.APNSCollapseID(m),
		},
		Payload: &messaging.APNSPayload{
			Aps: &messaging.Aps{
				MutableContent: true,
				Alert: &messaging.ApsAlert{
					Title: "",
					Body:  "New message",
				},
			},
			CustomData: map[string]any{
				"id":      m.ID,
				"time":    fmt.Sprintf("%d", m.Time),
				"event":   "poll_request",
				"topic":   "mytopic",
				"message": "New message",
				"poll_id": "fOv6k1QbCzo6",
			},
		},
	}, fbm.APNS)
	require.Equal(t, map[string]string{
		"id":      m.ID,
		"time":    fmt.Sprintf("%d", m.Time),
		"event":   "poll_request",
		"topic":   "mytopic",
		"message": "New message",
		"poll_id": "fOv6k1QbCzo6",
	}, fbm.Data)
}

func TestToFirebaseMessage_ProtectedContentNeverInTopicPayload(t *testing.T) {
	m := model.NewDefaultMessage("private-alerts", "secret message")
	m.Title = "secret title"
	m.Tags = []string{"secret-tag"}
	fbm, err := toFirebaseMessage(m, &testAuther{Allow: false})
	require.Nil(t, err)
	b, err := json.Marshal(fbm)
	require.Nil(t, err)
	require.NotContains(t, string(b), "secret")
}

func TestToFirebaseSender_Abuse(t *testing.T) {
	sender := &testFirebaseSender{allowed: 2}
	client := newFirebaseClient(sender, &testAuther{}, nil)
	visitor := newVisitor(newVisitorEnv(newTestConfig(t, ""), limit.New(&limit.Config{}), newMemTestCache(t), nil), netip.MustParseAddr("1.2.3.4"), nil)

	require.Nil(t, client.Send(visitor, &model.Message{Topic: "mytopic"}))
	require.Equal(t, 1, len(sender.Messages()))

	require.Nil(t, client.Send(visitor, &model.Message{Topic: "mytopic"}))
	require.Equal(t, 2, len(sender.Messages()))

	require.Equal(t, errFirebaseQuotaExceeded, client.Send(visitor, &model.Message{Topic: "mytopic"}))
	require.Equal(t, 2, len(sender.Messages()))

	sender.messages = make([]*messaging.Message, 0) // Reset to test that time limit is working
	require.Equal(t, errFirebaseTemporarilyBanned, client.Send(visitor, &model.Message{Topic: "mytopic"}))
	require.Equal(t, 0, len(sender.Messages()))
}

func TestNewFirebaseResponse(t *testing.T) {
	body := `{"error":{"code":429,"message":"Resource has been exhausted (e.g. check quota).","status":"RESOURCE_EXHAUSTED"}}`
	resp := &http.Response{
		StatusCode: http.StatusTooManyRequests,
		Header:     http.Header{"Retry-After": []string{"60"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
	response := newFirebaseResponse(resp)
	require.Equal(t, http.StatusTooManyRequests, response.status)
	require.Equal(t, "60", response.retryAfter)
	require.Equal(t, body, response.body)
}

func TestNewFirebaseResponse_TruncatesBody(t *testing.T) {
	resp := &http.Response{
		StatusCode: http.StatusTooManyRequests,
		Header:     http.Header{},
		Body:       io.NopCloser(strings.NewReader(strings.Repeat("x", fcmErrorBodyLogLimit+100))),
	}
	response := newFirebaseResponse(resp)
	require.Equal(t, fcmErrorBodyLogLimit, len(response.body))
	require.Equal(t, "", response.retryAfter)
}

func TestFirebaseSendError_Context(t *testing.T) {
	err := &firebaseSendError{
		err: errors.New("resource has been exhausted"),
		response: &firebaseResponse{
			status:     429,
			retryAfter: "60",
			body:       `{"error":{"code":429}}`,
			duration:   250 * time.Millisecond,
		},
	}
	require.Equal(t, "resource has been exhausted", err.Error())
	require.Equal(t, "resource has been exhausted", err.Context()["error"])
	require.Equal(t, 429, err.Context()["firebase_http_status"])
	require.Equal(t, "60", err.Context()["firebase_retry_after"])
	require.Equal(t, `{"error":{"code":429}}`, err.Context()["firebase_response_body"])
	require.Equal(t, int64(250), err.Context()["firebase_duration_ms"])
}

func TestToFirebaseMessage_APNSCollapseIDMatchesTokenPath(t *testing.T) {
	// While a device switches between topic and device delivery it can get a message both ways; the same
	// collapse ID makes the second alert replace the first
	m := model.NewDefaultMessage("mytopic", "this is a message")
	fbm, err := toFirebaseMessage(m, nil)
	require.Nil(t, err)
	require.Equal(t, firebase.APNSCollapseID(m), fbm.APNS.Headers["apns-collapse-id"])

	m = model.NewDefaultMessage("mytopic", "updated message")
	m.SequenceID = "seq1"
	fbm, err = toFirebaseMessage(m, nil)
	require.Nil(t, err)
	require.Equal(t, firebase.APNSCollapseID(m), fbm.APNS.Headers["apns-collapse-id"])

	// Protected topic: the poll request keeps the message's collapse ID, which does not give away the sequence ID
	fbm, err = toFirebaseMessage(m, &testAuther{Allow: false})
	require.Nil(t, err)
	require.Equal(t, "poll_request", fbm.Data["event"])
	require.Equal(t, firebase.APNSCollapseID(m), fbm.APNS.Headers["apns-collapse-id"])
	require.NotContains(t, fbm.APNS.Headers["apns-collapse-id"], "seq1")
}

// TestFirebaseSender_RequestsGolden pins the exact bytes of every request sent to FCM for a topic: every event,
// priority and optional field, long bodies, and the poll request that a protected topic gets instead. The golden
// file was captured from the Firebase Admin SDK (v4.23.0), so the requests stay what FCM got from it. To accept
// an intended change, run with NTFY_UPDATE_GOLDEN=1 and review the diff of the golden file.
func TestFirebaseSender_RequestsGolden(t *testing.T) {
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
	sender := newTestFirebaseSenderImpl(t, server.URL)
	authers := map[string]user.Auther{
		"noauth":    nil,
		"allowed":   &testAuther{Allow: true},
		"protected": &testAuther{Allow: false},
	}
	actual := make(map[string]string)
	for name, newMessage := range firebaseGoldenMessages() {
		for autherName, auther := range authers {
			key := fmt.Sprintf("%s/%s", name, autherName)
			fbm, err := toFirebaseMessage(newMessage(), auther)
			require.Nil(t, err, key)
			require.Nil(t, sender.Send(fbm), key)
			require.Equal(t, "POST /projects/test/messages:send application/json", request, key)
			if len(body) > 1500 {
				body = fmt.Sprintf("%d bytes, sha256 %x", len(body), sha256.Sum256([]byte(body)))
			}
			actual[key] = body
		}
	}
	b, err := json.MarshalIndent(actual, "", "  ")
	require.Nil(t, err)
	if os.Getenv("NTFY_UPDATE_GOLDEN") != "" {
		require.Nil(t, os.MkdirAll(filepath.Dir(firebaseRequestsGoldenFile), 0755))
		require.Nil(t, os.WriteFile(firebaseRequestsGoldenFile, append(b, '\n'), 0644))
	}
	expected, err := os.ReadFile(firebaseRequestsGoldenFile)
	require.Nil(t, err)
	require.Equal(t, strings.TrimSpace(string(expected)), string(b))
}

// firebaseGoldenMessages returns one message (a new one per call) per case worth pinning
func firebaseGoldenMessages() map[string]func() *model.Message {
	newMessage := func(event string, change func(m *model.Message)) func() *model.Message {
		return func() *model.Message {
			m := &model.Message{
				ID:    "msgid0000001",
				Time:  1700000000,
				Event: event,
				Topic: "mytopic",
			}
			change(m)
			return m
		}
	}
	full := func(m *model.Message) {
		m.SequenceID = "seq-1"
		m.Title = "A \"quoted\" title <&> \u00fc"
		m.Message = "Line 1\nLine 2 with \"quotes\", <tags> & \u00e4\u00f6\u00fc \U0001F600"
		m.Priority = 5
		m.Tags = []string{"warning", "skull"}
		m.Click = "https://example.com/click?a=1&b=2"
		m.Icon = "https://example.com/icon.png"
		m.ContentType = "text/markdown"
		m.Encoding = "base64"
		m.PollID = "poll1"
		m.Expires = 1700003600
		m.Actions = []*model.Action{
			{
				ID:      "a1",
				Action:  "http",
				Label:   "Do it",
				Clear:   true,
				URL:     "https://example.com/do",
				Method:  "PUT",
				Headers: map[string]string{"X-A": "b"},
				Body:    "{\"a\":1}",
			},
			{
				ID:     "a2",
				Action: "view",
				Label:  "Open",
				URL:    "https://example.com",
			},
		}
		m.Attachment = &model.Attachment{
			Name:    "file \"1\".jpg",
			Type:    "image/jpeg",
			Size:    12345,
			Expires: 1700007200,
			URL:     "https://example.com/file/abc.jpg",
		}
	}
	nothing := func(m *model.Message) {
		// The message as it is
	}
	messages := map[string]func() *model.Message{
		"message_empty": newMessage(model.MessageEvent, nothing),
		"message_full":  newMessage(model.MessageEvent, full),
		"message_title_only": newMessage(model.MessageEvent, func(m *model.Message) {
			m.Title = "Only a title"
		}),
		"poll_request": newMessage(model.PollRequestEvent, func(m *model.Message) {
			m.Topic = fmt.Sprintf("%x", sha256.Sum256([]byte("https://ntfy.example.com/mytopic")))
			m.Message = "New message"
			m.PollID = "poll1"
		}),
		"poll_request_full": newMessage(model.PollRequestEvent, full),
		"delete": newMessage(model.MessageDeleteEvent, func(m *model.Message) {
			m.SequenceID = "seq-1"
		}),
		"delete_full": newMessage(model.MessageDeleteEvent, full),
		"clear": newMessage(model.MessageClearEvent, func(m *model.Message) {
			m.SequenceID = "seq-1"
		}),
		"clear_full": newMessage(model.MessageClearEvent, full),
		"keepalive_control": newMessage(model.KeepaliveEvent, func(m *model.Message) {
			m.Topic = firebaseControlTopic
		}),
		"keepalive_poll": newMessage(model.KeepaliveEvent, func(m *model.Message) {
			m.Topic = firebasePollTopic
		}),
		"keepalive_full": newMessage(model.KeepaliveEvent, full),
		"open":           newMessage(model.OpenEvent, nothing),
		"unknown_event":  newMessage("something_else", full),
	}
	for priority := -1; priority <= 6; priority++ {
		messages[fmt.Sprintf("message_priority_%d", priority)] = newMessage(model.MessageEvent, func(m *model.Message) {
			m.Message = "hi"
			m.Priority = priority
		})
		messages[fmt.Sprintf("poll_request_priority_%d", priority)] = newMessage(model.PollRequestEvent, func(m *model.Message) {
			m.Message = "New message"
			m.Priority = priority
		})
	}
	bodies := map[string]string{
		"ascii":   "a",
		"quotes":  "\"",         // Escaped in JSON: two bytes for one
		"html":    "<",          // Escaped in JSON: six bytes for one
		"umlaut":  "\u00fc",     // Two bytes
		"emoji":   "\U0001F600", // Four bytes, cut in the middle by a byte cut
		"newline": "line\n",     // Mixed
	}
	for bodyName, unit := range bodies {
		for _, length := range []int{50, 97, 98, 99, 100, 101, 104, 500, 1800, 1900, 2000, 3000, 3900, 4000, 4100, 5000, 10000} {
			body := strings.Repeat(unit, length/len(unit)+1)[:length/len(unit)*len(unit)]
			name := fmt.Sprintf("message_long_%s_%d", bodyName, length)
			messages[name] = newMessage(model.MessageEvent, func(m *model.Message) {
				m.Message = body
			})
			messages[name+"_full"] = newMessage(model.MessageEvent, func(m *model.Message) {
				full(m)
				m.Message = body
			})
		}
	}
	messages["message_long_title"] = newMessage(model.MessageEvent, func(m *model.Message) {
		m.Title = strings.Repeat("t", 5000)
		m.Message = "short"
	})
	messages["message_long_click"] = newMessage(model.MessageEvent, func(m *model.Message) {
		m.Click = "https://example.com/" + strings.Repeat("c", 5000)
		m.Message = "short"
	})
	return messages
}

// newTestFirebaseSenderImpl returns a firebaseSenderImpl talking to the FCM endpoint at the given URL
func newTestFirebaseSenderImpl(t *testing.T, url string) *firebaseSenderImpl {
	keys := fcmtest.NewServer(t) // For the key file and its token endpoint
	client, err := fcm.NewClient(keys.KeyFile, fcm.WithEndpoint(url))
	require.Nil(t, err)
	return &firebaseSenderImpl{
		client: client,
	}
}
