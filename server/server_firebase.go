//go:build !nofirebase

package server

import (
	"context"
	"encoding/json"
	"errors"
	firebase "firebase.google.com/go/v4"
	"firebase.google.com/go/v4/errorutils"
	"firebase.google.com/go/v4/messaging"
	"fmt"
	"google.golang.org/api/option"
	"heckel.io/ntfy/v2/log"
	"heckel.io/ntfy/v2/model"
	"heckel.io/ntfy/v2/user"
	"heckel.io/ntfy/v2/util"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	// FirebaseAvailable is a constant used to indicate that Firebase support is available.
	// It can be disabled with the 'nofirebase' build tag.
	FirebaseAvailable = true

	fcmMessageLimit         = 4000
	fcmApnsBodyMessageLimit = 100
	fcmErrorBodyLogLimit    = 2048 // Bytes of a failed FCM response body to keep for logging
)

var (
	errFirebaseQuotaExceeded     = errors.New("quota exceeded for Firebase messages to topic")
	errFirebaseTemporarilyBanned = errors.New("visitor temporarily banned from using Firebase")
	errFirebaseLimited           = errors.New("not sent to Firebase, visitor or topic over the Firebase limit")
)

// firebaseResponse holds the details of a failed FCM HTTP response. The Firebase SDK reduces a failed
// response to its error message, which drops the error details (reason, quota metric) and the headers
// we need to tell the different 429s apart.
type firebaseResponse struct {
	status     int
	retryAfter string
	body       string
	duration   time.Duration // Total time of the send, including SDK retries
}

// firebaseSendError is a failed FCM send, along with the raw HTTP response details. It implements
// log.Contexter, so the details end up as fields on the existing log line.
type firebaseSendError struct {
	err      error
	response *firebaseResponse
}

// firebaseClient is a generic client that formats and sends messages to Firebase.
// The actual Firebase implementation is implemented in firebaseSenderImpl, to make it testable.
type firebaseClient struct {
	sender  firebaseSender
	auther  user.Auther
	limiter *firebaseLimiter // Only with experimental-firebase-limit; nil otherwise
}

func newFirebaseClient(sender firebaseSender, auther user.Auther, limiter *firebaseLimiter) *firebaseClient {
	return &firebaseClient{
		sender:  sender,
		auther:  auther,
		limiter: limiter,
	}
}

func (c *firebaseClient) Send(v *visitor, m *model.Message) error {
	if !v.FirebaseAllowed() {
		return errFirebaseTemporarilyBanned
	} else if c.limiter != nil && !c.limiter.Allow(v, m) {
		return errFirebaseLimited
	}
	fbm, err := toFirebaseMessage(m, c.auther)
	if err != nil {
		return err
	}
	ev := logvm(v, m).Tag(tagFirebase)
	if ev.IsTrace() {
		ev.Field("firebase_message", util.MaybeMarshalJSON(fbm)).Trace("Firebase message")
	}
	err = c.sender.Send(fbm)
	if errors.Is(err, errFirebaseQuotaExceeded) {
		logvm(v, m).
			Tag(tagFirebase).
			Err(err).
			Warn("Firebase quota exceeded (likely for topic), temporarily denying Firebase access to visitor")
		v.FirebaseTemporarilyDeny()
	}
	return err
}

// Observe counts a message a peer node sent to Firebase against the limit, so that it is cluster-wide
func (c *firebaseClient) Observe(m *model.Message) {
	if c.limiter != nil {
		c.limiter.Observe(m)
	}
}

// firebaseSender is an interface that represents a client that can send to Firebase Cloud Messaging.
// In tests, this can be implemented with a mock.
type firebaseSender interface {
	// Send sends a message to Firebase, or returns an error. It returns errFirebaseQuotaExceeded
	// if a rate limit has reached.
	Send(m *messaging.Message) error
}

// firebaseSenderImpl is a firebaseSender that actually talks to Firebase
type firebaseSenderImpl struct {
	client *messaging.Client
}

func newFirebaseSender(credentialsFile string) (firebaseSender, error) {
	fb, err := firebase.NewApp(context.Background(), nil, option.WithAuthCredentialsFile(option.ServiceAccount, credentialsFile))
	if err != nil {
		return nil, err
	}
	client, err := fb.Messaging(context.Background())
	if err != nil {
		return nil, err
	}
	return &firebaseSenderImpl{
		client: client,
	}, nil
}

func (c *firebaseSenderImpl) Send(m *messaging.Message) error {
	start := time.Now()
	_, err := c.client.Send(context.Background(), m)
	if err != nil && messaging.IsQuotaExceeded(err) {
		return errFirebaseQuotaExceeded
	} else if err != nil {
		if resp := errorutils.HTTPResponse(err); resp != nil {
			response := newFirebaseResponse(resp)
			response.duration = time.Since(start)
			return &firebaseSendError{
				err:      err,
				response: response,
			}
		}
	}
	return err
}

// newFirebaseResponse extracts the status, Retry-After header and (truncated) body of a failed FCM
// response. The SDK hands out a buffered copy of the response, so reading the body here is safe.
func newFirebaseResponse(resp *http.Response) *firebaseResponse {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, fcmErrorBodyLogLimit))
	return &firebaseResponse{
		status:     resp.StatusCode,
		retryAfter: resp.Header.Get("Retry-After"),
		body:       string(body),
	}
}

func (e *firebaseSendError) Error() string {
	return e.err.Error()
}

func (e *firebaseSendError) Unwrap() error {
	return e.err
}

func (e *firebaseSendError) Context() log.Context {
	return log.Context{
		"error":                  e.err.Error(),
		"firebase_http_status":   e.response.status,
		"firebase_retry_after":   e.response.retryAfter,
		"firebase_response_body": e.response.body,
		"firebase_duration_ms":   e.response.duration.Milliseconds(),
	}
}

// toFirebaseMessage converts a message to a Firebase message.
//
// Normal messages ("message"):
//   - For Android, we can receive data messages from Firebase and process them as code, so we just send all fields
//     in the "data" attribute. In the Android app, we then turn those into a notification and display it.
//   - On iOS, we are not allowed to receive data-only messages, so we build messages with an "alert" (with title and
//     message), and still send the rest of the data along in the "aps" attribute. We can then locally modify the
//     message in the Notification Service Extension.
//
// Keepalive messages ("keepalive"):
//   - On Android, we subscribe to the "~control" topic, which is used to restart the foreground service (if it died,
//     e.g. after an app update). We send these keepalive messages regularly (see Config.FirebaseKeepaliveInterval).
//   - On iOS, we subscribe to the "~poll" topic, which is used to poll all topics regularly. This is because iOS
//     does not allow any background or scheduled activity at all.
//
// Poll request messages ("poll_request"):
//   - Normal messages are turned into poll request messages if anonymous users are not allowed to read the message.
//     On Android, this will trigger the app to poll the topic and thereby displaying new messages.
//   - If UpstreamBaseURL is set, messages are forwarded as poll requests to an upstream server and then forwarded
//     to Firebase here. This is mainly for iOS to support self-hosted servers.
func toFirebaseMessage(m *model.Message, auther user.Auther) (*messaging.Message, error) {
	var data map[string]string // Mostly matches https://ntfy.sh/docs/subscribe/api/#json-message-format
	var apnsConfig *messaging.APNSConfig
	switch m.Event {
	case model.KeepaliveEvent, model.OpenEvent:
		data = map[string]string{
			"id":    m.ID,
			"time":  fmt.Sprintf("%d", m.Time),
			"event": m.Event,
			"topic": m.Topic,
		}
		apnsConfig = createAPNSBackgroundConfig(data)
	case model.PollRequestEvent:
		data = map[string]string{
			"id":      m.ID,
			"time":    fmt.Sprintf("%d", m.Time),
			"event":   m.Event,
			"topic":   m.Topic,
			"message": newMessageBody,
			"poll_id": m.PollID,
		}
		if m.Apple != nil {
			apple, err := json.Marshal(m.Apple)
			if err != nil {
				return nil, err
			}
			data["apple"] = string(apple)
		}
		apnsConfig = createAPNSAlertConfig(m, data)
	case model.MessageDeleteEvent, model.MessageClearEvent:
		data = map[string]string{
			"id":          m.ID,
			"time":        fmt.Sprintf("%d", m.Time),
			"event":       m.Event,
			"topic":       m.Topic,
			"sequence_id": m.SequenceID,
		}
		apnsConfig = createAPNSBackgroundConfig(data)
	case model.MessageEvent:
		if auther != nil {
			// If "anonymous read" for a topic is not allowed, we cannot send the message along
			// via Firebase. Instead, we send a "poll_request" message, asking the client to poll.
			//
			// The data map needs to contain all the fields for it to function properly. If not all
			// fields are set, the iOS app fails to decode the message.
			//
			// See https://github.com/binwiederhier/ntfy/pull/1345
			if err := auther.Authorize(nil, m.Topic, user.PermissionRead); err != nil {
				m = toPollRequest(m)
			}
		}
		data = map[string]string{
			"id":           m.ID,
			"time":         fmt.Sprintf("%d", m.Time),
			"event":        m.Event,
			"topic":        m.Topic,
			"sequence_id":  m.SequenceID,
			"priority":     fmt.Sprintf("%d", m.Priority),
			"tags":         strings.Join(m.Tags, ","),
			"click":        m.Click,
			"icon":         m.Icon,
			"title":        m.Title,
			"message":      m.Message,
			"content_type": m.ContentType,
			"encoding":     m.Encoding,
		}
		if len(m.Actions) > 0 {
			actions, err := json.Marshal(m.Actions)
			if err != nil {
				return nil, err
			}
			data["actions"] = string(actions)
		}
		if m.Apple != nil {
			apple, err := json.Marshal(m.Apple)
			if err != nil {
				return nil, err
			}
			data["apple"] = string(apple)
		}
		if m.Attachment != nil {
			data["attachment_name"] = m.Attachment.Name
			data["attachment_type"] = m.Attachment.Type
			data["attachment_size"] = fmt.Sprintf("%d", m.Attachment.Size)
			data["attachment_expires"] = fmt.Sprintf("%d", m.Attachment.Expires)
			data["attachment_url"] = m.Attachment.URL
		}
		if m.PollID != "" {
			data["poll_id"] = m.PollID
		}
		apnsConfig = createAPNSAlertConfig(m, data)
	}
	var androidConfig *messaging.AndroidConfig
	if m.Priority >= 4 {
		androidConfig = &messaging.AndroidConfig{
			Priority: "high",
		}
	}
	return maybeTruncateFCMMessage(&messaging.Message{
		Topic:   m.Topic,
		Data:    data,
		Android: androidConfig,
		APNS:    apnsConfig,
	}), nil
}

// maybeTruncateFCMMessage performs best-effort truncation of FCM messages.
// The docs say the limit is 4000 characters, but during testing it wasn't quite clear
// what fields matter; so we're just capping the serialized JSON to 4000 bytes.
func maybeTruncateFCMMessage(m *messaging.Message) *messaging.Message {
	s, err := json.Marshal(m)
	if err != nil {
		return m
	}
	if len(s) > fcmMessageLimit {
		over := len(s) - fcmMessageLimit + 16 // = len("truncated":"1",), sigh ...
		message, ok := m.Data["message"]
		if ok && len(message) > over {
			m.Data["truncated"] = "1"
			m.Data["message"] = message[:len(message)-over]
		}
	}
	return m
}

// createAPNSAlertConfig creates an APNS config for iOS notifications that show up as an alert (only relevant for iOS).
// We must set the Alert struct ("alert"), and we need to set MutableContent ("mutable-content"), so the Notification Service
// Extension in iOS can modify the message.
//
// For critical alerts (see appleCritical), we set the critical sound and interruption level, which
// makes iOS break through Focus, Do Not Disturb and the mute switch. This only works if the app
// has the critical alerts entitlement, and the user has allowed critical alerts for the app.
func createAPNSAlertConfig(m *model.Message, data map[string]string) *messaging.APNSConfig {
	apnsData := make(map[string]any)
	for k, v := range data {
		apnsData[k] = v
	}
	aps := &messaging.Aps{
		MutableContent: true,
		Alert: &messaging.ApsAlert{
			Title: m.Title,
			Body:  maybeTruncateAPNSBodyMessage(m.Message),
		},
	}
	config := &messaging.APNSConfig{
		Payload: &messaging.APNSPayload{
			CustomData: apnsData,
			Aps:        aps,
		},
	}
	if appleCritical(m) {
		sound, volume := "default", 1.0
		if m.Apple != nil {
			if m.Apple.Sound != "" {
				sound = m.Apple.Sound
			}
			if m.Apple.Volume > 0 {
				volume = m.Apple.Volume
			}
		}
		config.Headers = map[string]string{
			"apns-push-type": "alert",
			"apns-priority":  "10",
		}
		aps.CriticalSound = &messaging.CriticalSound{
			Critical: true,
			Name:     sound,
			Volume:   volume,
		}
		aps.CustomData = map[string]any{
			"interruption-level": "critical",
		}
	}
	return config
}

// createAPNSBackgroundConfig creates an APNS config for a silent background message (only relevant for iOS). Apple only
// allows us to send 2-3 of these notifications per hour, and delivery not guaranteed. We use this only for the ~poll
// topic, which triggers the iOS app to poll all topics for changes.
//
// See https://developer.apple.com/documentation/usernotifications/setting_up_a_remote_notification_server/pushing_background_updates_to_your_app
func createAPNSBackgroundConfig(data map[string]string) *messaging.APNSConfig {
	apnsData := make(map[string]any)
	for k, v := range data {
		apnsData[k] = v
	}
	return &messaging.APNSConfig{
		Headers: map[string]string{
			"apns-push-type": "background",
			"apns-priority":  "5",
		},
		Payload: &messaging.APNSPayload{
			Aps: &messaging.Aps{
				ContentAvailable: true,
			},
			CustomData: apnsData,
		},
	}
}

// maybeTruncateAPNSBodyMessage truncates the body for APNS.
//
// The "body" of the push notification can contain the entire message, which would count doubly for the overall length
// of the APNS payload. I set a limit of 100 characters before truncating the notification "body" with ellipsis.
// The message would not be changed (unless truncated for being too long). Note: if the payload is too large (>4KB),
// APNS will simply reject / discard the notification, meaning it will never arrive on the iOS device.
func maybeTruncateAPNSBodyMessage(s string) string {
	if len(s) >= fcmApnsBodyMessageLimit {
		over := len(s) - fcmApnsBodyMessageLimit + 3 // len("...")
		return s[:len(s)-over] + "..."
	}
	return s
}

// toPollRequest converts a message to a poll request message.
//
// This empties all the fields that are not needed for a poll request and just sets the required fields,
// most importantly, the PollID.
func toPollRequest(m *model.Message) *model.Message {
	pr := model.NewPollRequestMessage(m.Topic, m.ID)
	pr.ID = m.ID
	pr.Time = m.Time
	pr.Priority = m.Priority // Keep priority
	pr.ContentType = m.ContentType
	pr.Encoding = m.Encoding
	pr.Apple = m.Apple // Keep iOS options, so critical alerts work on topics without anonymous read access
	return pr
}
