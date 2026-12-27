//go:build !nofirebase

package firebase

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math"
	"strings"

	"firebase.google.com/go/v4/messaging"
	"heckel.io/ntfy/v2/device"
	"heckel.io/ntfy/v2/model"
)

// Constants of the Firebase payloads (the comment covers the exported one for golint)
const (
	// Limits and defaults
	messageLimit    = 4000          // Bytes of a serialized FCM message, see TruncateMessage
	newMessageBody  = "New message" // Alert body of poll requests
	defaultPriority = 3
	highPriority    = 4 // From here on, Android gets a high priority message

	// FCM data fields and Android
	fcmDataTitle           = "title"
	fcmDataMessage         = "message"
	fcmDataTruncated       = "truncated"
	fcmDataTruncatedValue  = "1"
	fcmTruncatedJSON       = `,"truncated":"1"` // What marking a message as truncated adds to its JSON
	fcmAndroidPriorityHigh = "high"

	// APNs headers and their values
	apnsHeaderPushType     = "apns-push-type"
	apnsHeaderPriority     = "apns-priority"
	APNSHeaderCollapseID   = "apns-collapse-id"
	apnsPushTypeAlert      = "alert"
	apnsPushTypeBackground = "background"
	apnsPriorityImmediate  = "10"
	apnsPriorityBackground = "5"

	// Presentation of iOS alerts, see "iOS presentation" in https://github.com/binwiederhier/ntfy/issues/2251
	apnsInterruptionLevel  = "interruption-level"
	apnsRelevanceScore     = "relevance-score"
	apnsLevelPassive       = "passive"
	apnsLevelActive        = "active"
	apnsLevelTimeSensitive = "time-sensitive"
	apnsSoundDefault       = "default"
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
		fcmDataTitle:   m.Title,
		fcmDataMessage: m.Message,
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
		"id":           m.ID,
		"time":         fmt.Sprintf("%d", m.Time),
		"event":        m.Event,
		"topic":        m.Topic,
		fcmDataMessage: newMessageBody,
		"poll_id":      m.PollID,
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

// APNSCollapseID returns the collapse ID of a message's iOS alert: a hash of its topic and sequence ID, so
// an update replaces the notification it updates, or of its message ID. The hash keeps the same sequence
// ID on two topics apart, and does not give it away where the content is withheld. Topic and device sends
// use the same, so a copy of a message that arrives both ways (while a device switches) replaces the first.
func APNSCollapseID(m *model.Message) string {
	id := m.ID
	if m.SequenceID != "" {
		id = m.SequenceID
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%s/%s", m.Topic, id))))
}

// TruncateMessage performs best-effort truncation of FCM messages.
// The docs say the limit is 4000 characters, but during testing it wasn't quite clear
// what fields matter; so we're just capping the serialized JSON to 4000 bytes.
//
// A topic message carries the message twice, in the data and in the APNs custom data (for iOS), so both
// copies are cut and marked as truncated. Cutting only the data left the iOS copy at full length, and
// FCM rejected messages close to 4 KB as too large, for all platforms.
func TruncateMessage(m *messaging.Message) *messaging.Message {
	message, ok := m.Data[fcmDataMessage]
	if !ok {
		return m
	}
	apnsData := apnsMessageCopy(m)
	copies := 1
	if apnsData != nil {
		copies = 2
	}
	for {
		s, err := json.Marshal(m)
		if err != nil || len(s) <= messageLimit || message == "" {
			return m
		}
		over := len(s) - messageLimit
		if m.Data[fcmDataTruncated] == "" {
			over += len(fcmTruncatedJSON) * copies
		}
		// Escaped characters take more room in the JSON than in the message, so cut by the message's own
		// ratio of JSON bytes to bytes; a character split by the cut may take another round
		escaped, err := json.Marshal(message)
		if err != nil {
			return m
		}
		ratio := float64(len(escaped)-2) / float64(len(message))
		cut := int(math.Ceil(float64(over) / float64(copies) / ratio))
		message = message[:max(0, len(message)-cut)]
		m.Data[fcmDataTruncated] = fcmDataTruncatedValue
		m.Data[fcmDataMessage] = message
		if apnsData != nil {
			apnsData[fcmDataTruncated] = fcmDataTruncatedValue
			apnsData[fcmDataMessage] = message
		}
	}
}

// apnsMessageCopy returns the APNs custom data of a message if it holds a copy of the message, or nil
func apnsMessageCopy(m *messaging.Message) map[string]any {
	if m.APNS == nil || m.APNS.Payload == nil || m.APNS.Payload.CustomData == nil {
		return nil
	}
	if _, ok := m.APNS.Payload.CustomData[fcmDataMessage].(string); !ok {
		return nil
	}
	return m.APNS.Payload.CustomData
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
	if m.Priority < highPriority {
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
// Android gets the data only (as on topics). iOS gets only the APNs part, always an alert.
func toDeviceMessage(m *model.Message, platform, baseURL string) (*messaging.Message, error) {
	data, err := deviceData(m)
	if err != nil {
		return nil, err
	}
	switch {
	case !deviceGets(platform, m.Event):
		return nil, fmt.Errorf("unexpected event %s for platform %s", m.Event, platform)
	case platform == device.PlatformAndroid:
		return TruncateMessage(&messaging.Message{
			Data:    data,
			Android: AndroidConfig(m),
		}), nil
	case platform == device.PlatformIOS:
		return toIOSAlertMessage(m, data, baseURL), nil
	default:
		return nil, fmt.Errorf("unexpected platform %s", platform)
	}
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

// deviceGets returns true if the devices of a platform get an event. The iOS app ignores deletes and
// clears, and silent pushes for them would only use up Apple's budget for background pushes.
func deviceGets(platform, event string) bool {
	silent := event == model.MessageDeleteEvent || event == model.MessageClearEvent
	return isDeviceEvent(event) && (platform != device.PlatformIOS || !silent)
}

// deviceData returns the data fields of a device event (see isDeviceEvent)
func deviceData(m *model.Message) (map[string]string, error) {
	switch m.Event {
	case model.MessageEvent:
		return MessageData(m)
	case model.PollRequestEvent:
		return PollRequestData(m), nil
	case model.MessageDeleteEvent, model.MessageClearEvent:
		return ActionData(m), nil
	default:
		return nil, fmt.Errorf("unexpected event %s", m.Event)
	}
}

// withFID returns a copy of the message addressed to the given FID; the copies share the rest, which no
// one changes once built
func withFID(m *messaging.Message, fid string) *messaging.Message {
	c := *m
	c.Fid = fid
	return &c
}

// toIOSAlertMessage builds the alert for an iOS device. Title and message are sent once, in aps.alert and
// not in the data, with the presentation by priority, since that is what iOS shows if the Notification
// Service Extension fails.
func toIOSAlertMessage(m *model.Message, data map[string]string, baseURL string) *messaging.Message {
	customData := make(map[string]any)
	for k, v := range data {
		if k != fcmDataTitle && k != fcmDataMessage {
			customData[k] = v
		}
	}
	priority := m.Priority
	if priority == 0 {
		priority = defaultPriority
	}
	level, sound, relevance := apnsPresentation(priority)
	return maybeTruncateAPNSMessage(&messaging.Message{
		APNS: &messaging.APNSConfig{
			Headers: map[string]string{
				apnsHeaderPushType:   apnsPushTypeAlert,
				apnsHeaderPriority:   apnsPriorityImmediate,
				APNSHeaderCollapseID: APNSCollapseID(m),
			},
			Payload: &messaging.APNSPayload{
				Aps: &messaging.Aps{
					Alert: &messaging.ApsAlert{
						Title: m.Title,
						Body:  data[fcmDataMessage], // The message, or "New message" for a poll request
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
	case priority == defaultPriority:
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
		over := len(s) - messageLimit + len(fcmTruncatedJSON)
		alert.Body = alert.Body[:max(0, len(alert.Body)-over)]
	}
}
