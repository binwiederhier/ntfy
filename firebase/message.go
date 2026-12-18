//go:build !nofirebase

package firebase

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"

	"firebase.google.com/go/v4/messaging"
	"heckel.io/ntfy/v2/device"
	"heckel.io/ntfy/v2/model"
)

// APNs header values and presentation of device sends to iOS, see "iOS presentation" in
// https://github.com/binwiederhier/ntfy/issues/2251
const (
	apnsHeaderPushType      = "apns-push-type"
	apnsHeaderPriority      = "apns-priority"
	APNSHeaderCollapseID    = "apns-collapse-id"
	apnsPushTypeAlert       = "alert"
	apnsPushTypeBackground  = "background"
	apnsPriorityImmediate   = "10"
	apnsPriorityBackground  = "5"
	apnsInterruptionLevel   = "interruption-level"
	apnsRelevanceScore      = "relevance-score"
	apnsLevelPassive        = "passive"
	apnsLevelActive         = "active"
	apnsLevelTimeSensitive  = "time-sensitive"
	apnsSoundDefault        = "default"
	fcmAndroidPriorityHigh  = "high"
	fcmDataTruncated        = "truncated"
	fcmDataTruncatedValue   = "1"
	fcmDataTitle            = "title"
	fcmDataMessage          = "message"
	messageLimit            = 4000          // Bytes of a serialized FCM message, see TruncateMessage
	newMessageBody          = "New message" // Alert body of poll requests
	firebaseDefaultPriority = 3
	firebaseHighPriority    = 4 // From here on, Android gets a high priority message
)

var (
	// apnsRelevanceScores are the relevance scores of iOS alerts by priority (index); below the topic's
	// minimum priority, the score is 0
	apnsRelevanceScores = []float64{0, 0, 0.25, 0.5, 0.75, 1}
)

// MessageData returns the data fields of a message, which mostly match the JSON message format
func MessageData(m *model.Message) (map[string]string, error) {
	data := map[string]string{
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
	return data, nil
}

// PollRequestData returns the data fields of a poll request
func PollRequestData(m *model.Message) map[string]string {
	return map[string]string{
		"id":      m.ID,
		"time":    fmt.Sprintf("%d", m.Time),
		"event":   m.Event,
		"topic":   m.Topic,
		"message": newMessageBody,
		"poll_id": m.PollID,
	}
}

// ActionData returns the data fields of a message update: a delete or a clear
func ActionData(m *model.Message) map[string]string {
	return map[string]string{
		"id":          m.ID,
		"time":        fmt.Sprintf("%d", m.Time),
		"event":       m.Event,
		"topic":       m.Topic,
		"sequence_id": m.SequenceID,
	}
}

// APNSCollapseID returns the collapse ID of a message's iOS alert: the sequence ID, so an update replaces the
// notification it updates, else the message ID. Topic and device sends use the same, so a copy of a message
// that arrives both ways (while a device switches) replaces the first.
func APNSCollapseID(m *model.Message) string {
	if m.SequenceID != "" {
		return m.SequenceID
	}
	return m.ID
}

// TruncateMessage performs best-effort truncation of FCM messages.
// The docs say the limit is 4000 characters, but during testing it wasn't quite clear
// what fields matter; so we're just capping the serialized JSON to 4000 bytes.
func TruncateMessage(m *messaging.Message) *messaging.Message {
	s, err := json.Marshal(m)
	if err != nil {
		return m
	}
	if len(s) > messageLimit {
		over := len(s) - messageLimit + 16 // = len("truncated":"1",), sigh ...
		message, ok := m.Data["message"]
		if ok && len(message) > over {
			m.Data["truncated"] = "1"
			m.Data["message"] = message[:len(message)-over]
		}
	}
	return m
}

// APNSBackgroundConfig creates an APNS config for a silent background message (only relevant for iOS). Apple only
// allows us to send 2-3 of these notifications per hour, and delivery not guaranteed. We use this only for the ~poll
// topic, which triggers the iOS app to poll all topics for changes.
//
// See https://developer.apple.com/documentation/usernotifications/setting_up_a_remote_notification_server/pushing_background_updates_to_your_app
func APNSBackgroundConfig(data map[string]string) *messaging.APNSConfig {
	apnsData := make(map[string]any)
	for k, v := range data {
		apnsData[k] = v
	}
	return &messaging.APNSConfig{
		Headers: map[string]string{
			apnsHeaderPushType: apnsPushTypeBackground,
			apnsHeaderPriority: apnsPriorityBackground,
		},
		Payload: &messaging.APNSPayload{
			Aps: &messaging.Aps{
				ContentAvailable: true,
			},
			CustomData: apnsData,
		},
	}
}

// AndroidConfig returns the Android config of a message: high priority from priority 4 on, else none
func AndroidConfig(m *model.Message) *messaging.AndroidConfig {
	if m.Priority < firebaseHighPriority {
		return nil
	}
	return &messaging.AndroidConfig{
		Priority: fcmAndroidPriorityHigh,
	}
}

// toDeviceMessage converts a message to a Firebase message for the devices of a platform, without the FID
// (see withFID); the FCM payload limit does not count the target. Unlike the topic payload, it always carries
// the full content: the service checked each device user's read access, and an FID reaches only that one device.
//
// Android gets the data only (as on topics). iOS gets only the APNs part, with title and message once,
// in aps.alert, and the presentation by priority (and the topic's minimum priority), since that is what
// iOS shows if the Notification Service Extension fails.
func toDeviceMessage(m *model.Message, platform, baseURL string) (*messaging.Message, error) {
	var data map[string]string
	switch m.Event {
	case model.MessageEvent:
		var err error
		if data, err = MessageData(m); err != nil {
			return nil, err
		}
	case model.PollRequestEvent:
		data = PollRequestData(m)
	case model.MessageDeleteEvent, model.MessageClearEvent:
		data = ActionData(m)
	default:
		return nil, fmt.Errorf("unexpected event %s", m.Event)
	}
	if platform == device.PlatformIOS {
		return toIOSDeviceMessage(m, data, baseURL), nil
	}
	return TruncateMessage(&messaging.Message{
		Data:    data,
		Android: AndroidConfig(m),
	}), nil
}

// isDeviceEvent returns true for the events that devices get
func isDeviceEvent(event string) bool {
	switch event {
	case model.MessageEvent, model.PollRequestEvent, model.MessageDeleteEvent, model.MessageClearEvent:
		return true
	default:
		return false
	}
}

// withFID returns a copy of the message addressed to the given FID; the copies share the rest, which no
// one changes once built
func withFID(m *messaging.Message, fid string) *messaging.Message {
	c := *m
	c.Fid = fid
	return &c
}

// toIOSDeviceMessage builds the APNs-only message for an iOS device: a background push for message
// updates, an alert for everything else
func toIOSDeviceMessage(m *model.Message, data map[string]string, baseURL string) *messaging.Message {
	if m.Event == model.MessageDeleteEvent || m.Event == model.MessageClearEvent {
		return &messaging.Message{
			APNS: APNSBackgroundConfig(data),
		}
	}
	customData := make(map[string]any)
	for k, v := range data {
		if k != fcmDataTitle && k != fcmDataMessage {
			customData[k] = v
		}
	}
	priority := m.Priority
	if priority == 0 {
		priority = firebaseDefaultPriority
	}
	level, sound, relevance := apnsPresentation(priority)
	collapseID := APNSCollapseID(m)
	body := m.Message
	if m.Event == model.PollRequestEvent {
		body = newMessageBody
	}
	return maybeTruncateAPNSMessage(&messaging.Message{
		APNS: &messaging.APNSConfig{
			Headers: map[string]string{
				apnsHeaderPushType:   apnsPushTypeAlert,
				apnsHeaderPriority:   apnsPriorityImmediate,
				APNSHeaderCollapseID: collapseID,
			},
			Payload: &messaging.APNSPayload{
				Aps: &messaging.Aps{
					Alert: &messaging.ApsAlert{
						Title: m.Title,
						Body:  body,
					},
					MutableContent: true,
					Sound:          sound,
					ThreadID:       apnsThreadID(m, baseURL),
					CustomData: map[string]any{
						apnsInterruptionLevel: level,
						apnsRelevanceScore:    relevance,
					},
				},
				CustomData: customData,
			},
		},
	})
}

// apnsPresentation returns the interruption level, sound and relevance score of an iOS alert by priority
func apnsPresentation(priority int) (level string, sound string, relevance float64) {
	relevance = apnsRelevanceScores[min(max(priority, 0), len(apnsRelevanceScores)-1)]
	switch {
	case priority <= 2:
		return apnsLevelPassive, "", relevance
	case priority == firebaseDefaultPriority:
		return apnsLevelActive, apnsSoundDefault, relevance
	default:
		return apnsLevelTimeSensitive, apnsSoundDefault, relevance
	}
}

// apnsThreadID groups notifications by topic: sha256(topic URL), the value the app registers for self-hosted
// topics. A poll request forwarded from a self-hosted server already has that hash as its topic.
func apnsThreadID(m *model.Message, baseURL string) string {
	if m.Event == model.PollRequestEvent {
		return m.Topic
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%s/%s", baseURL, m.Topic))))
}

// maybeTruncateAPNSMessage cuts the alert body of an iOS message so that the serialized message fits
// the FCM limit, and marks it as truncated, so the app fetches the full message by its ID
func maybeTruncateAPNSMessage(m *messaging.Message) *messaging.Message {
	alert := m.APNS.Payload.Aps.Alert
	for {
		s, err := json.Marshal(m)
		if err != nil || len(s) <= messageLimit || alert.Body == "" {
			return m
		}
		// Escaped characters take more room in the JSON than in the body, so this may take another round
		m.APNS.Payload.CustomData[fcmDataTruncated] = fcmDataTruncatedValue
		over := len(s) - messageLimit + len(`,"truncated":"1"`)
		alert.Body = alert.Body[:max(0, len(alert.Body)-over)]
	}
}
