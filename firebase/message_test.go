//go:build !nofirebase

package firebase

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"heckel.io/ntfy/v2/device"
	"heckel.io/ntfy/v2/firebase/fcm/messaging"
	"heckel.io/ntfy/v2/model"
)

const (
	testBaseURL = "https://ntfy.sh"
	goldenFile  = "testdata/device_messages.golden.json"
)

func TestToDeviceMessage_Android(t *testing.T) {
	m := model.NewDefaultMessage("private-alerts", "Front door opened")
	m.Title = "Door"
	m.Priority = 4
	fbm, err := toDeviceMessage(m, device.PlatformAndroid, testBaseURL)
	require.Nil(t, err)
	require.Equal(t, "", fbm.Fid) // Set per device, see withFID
	require.Equal(t, "", fbm.Topic)
	require.Nil(t, fbm.APNS)
	require.Equal(t, &messaging.AndroidConfig{
		Priority: "high",
	}, fbm.Android)
	require.Equal(t, "message", fbm.Data["event"])
	require.Equal(t, "Door", fbm.Data["title"])
	require.Equal(t, "Front door opened", fbm.Data["message"]) // Full content, even if the topic is protected
	require.Equal(t, "4", fbm.Data["priority"])
}

func TestToDeviceMessage_IOS(t *testing.T) {
	m := model.NewDefaultMessage("backups-alerts", "/var at 98%")
	m.Title = "Disk full"
	m.Priority = 5
	m.SequenceID = "seq1"
	fbm, err := toDeviceMessage(m, device.PlatformIOS, testBaseURL)
	require.Nil(t, err)
	require.Equal(t, "", fbm.Fid) // Set per device, see withFID
	require.Nil(t, fbm.Android)
	require.Nil(t, fbm.Data)
	require.Equal(t, map[string]string{
		"apns-push-type":   "alert",
		"apns-priority":    "10",
		"apns-collapse-id": APNSCollapseID(m),
	}, fbm.APNS.Headers)
	aps := fbm.APNS.Payload.Aps
	require.Equal(t, &messaging.ApsAlert{
		Title: "Disk full",
		Body:  "/var at 98%",
	}, aps.Alert)
	require.True(t, aps.MutableContent)
	require.Equal(t, "default", aps.Sound)
	require.Equal(t, fmt.Sprintf("%x", sha256.Sum256([]byte(testBaseURL+"/backups-alerts"))), aps.ThreadID)
	require.Equal(t, "time-sensitive", aps.CustomData["interruption-level"])
	require.Equal(t, 1.0, aps.CustomData["relevance-score"])

	// Title and message travel once, in the alert
	custom := fbm.APNS.Payload.CustomData
	require.Equal(t, "message", custom["event"])
	require.Equal(t, m.ID, custom["id"])
	require.Equal(t, "5", custom["priority"])
	require.NotContains(t, custom, "title")
	require.NotContains(t, custom, "message")
}

func TestToDeviceMessage_IOSPresentation(t *testing.T) {
	for _, tc := range []struct {
		priority  int
		level     string
		sound     string
		relevance float64
	}{
		{1, "passive", "", 0},
		{2, "passive", "", 0.25},
		{0, "active", "default", 0.5}, // Default priority
		{3, "active", "default", 0.5},
		{4, "time-sensitive", "default", 0.75},
		{5, "time-sensitive", "default", 1},
	} {
		m := model.NewDefaultMessage("mytopic", "hi")
		m.Priority = tc.priority
		fbm, err := toDeviceMessage(m, device.PlatformIOS, testBaseURL)
		require.Nil(t, err)
		aps := fbm.APNS.Payload.Aps
		name := fmt.Sprintf("priority %d", tc.priority)
		require.Equal(t, tc.level, aps.CustomData["interruption-level"], name)
		require.Equal(t, tc.sound, aps.Sound, name)
		require.Equal(t, tc.relevance, aps.CustomData["relevance-score"], name)
		require.Equal(t, APNSCollapseID(m), fbm.APNS.Headers["apns-collapse-id"], name)
	}
}

func TestToDeviceMessage_IOSTruncated(t *testing.T) {
	m := model.NewDefaultMessage("mytopic", strings.Repeat("x", 5000))
	fbm, err := toDeviceMessage(m, device.PlatformIOS, testBaseURL)
	require.Nil(t, err)
	b, err := json.Marshal(fbm)
	require.Nil(t, err)
	require.LessOrEqual(t, len(b), messageLimit)
	require.Equal(t, "1", fbm.APNS.Payload.CustomData["truncated"])
	require.Greater(t, len(fbm.APNS.Payload.Aps.Alert.Body), 3000)
}

func TestToDeviceMessage_AndroidTruncated(t *testing.T) {
	m := model.NewDefaultMessage("mytopic", strings.Repeat("x", 5000))
	fbm, err := toDeviceMessage(m, device.PlatformAndroid, testBaseURL)
	require.Nil(t, err)
	b, err := json.Marshal(fbm)
	require.Nil(t, err)
	require.LessOrEqual(t, len(b), messageLimit)
	require.Equal(t, "1", fbm.Data["truncated"])
}

func TestToDeviceMessage_Delete(t *testing.T) {
	m := model.NewActionMessage(model.MessageDeleteEvent, "mytopic", "seq1")
	fbm, err := toDeviceMessage(m, device.PlatformAndroid, testBaseURL)
	require.Nil(t, err)
	require.Equal(t, "message_delete", fbm.Data["event"])
	require.Equal(t, "seq1", fbm.Data["sequence_id"])
	require.Equal(t, "0", fbm.Data["priority"])

	// The iOS app ignores deletes and clears, so there is no payload for it
	require.True(t, deviceGets(device.PlatformAndroid, m.Event))
	require.False(t, deviceGets(device.PlatformIOS, m.Event))
	_, err = toDeviceMessage(m, device.PlatformIOS, testBaseURL)
	require.NotNil(t, err)
}

func TestToDeviceMessage_PollRequest(t *testing.T) {
	// A poll request forwarded from a self-hosted server: the topic is already sha256(topic URL)
	topic := fmt.Sprintf("%x", sha256.Sum256([]byte("https://ntfy.example.com/mytopic")))
	m := model.NewPollRequestMessage(topic, "poll1")
	fbm, err := toDeviceMessage(m, device.PlatformIOS, testBaseURL)
	require.Nil(t, err)
	require.Equal(t, topic, fbm.APNS.Payload.Aps.ThreadID)
	require.Equal(t, "New message", fbm.APNS.Payload.Aps.Alert.Body)
	require.Equal(t, "poll_request", fbm.APNS.Payload.CustomData["event"])
	require.Equal(t, "poll1", fbm.APNS.Payload.CustomData["poll_id"])
}

func TestToDeviceMessage_RejectsOtherEvents(t *testing.T) {
	require.False(t, isDeviceEvent(model.KeepaliveEvent))
	_, err := toDeviceMessage(model.NewKeepaliveMessage("mytopic"), device.PlatformIOS, testBaseURL)
	require.NotNil(t, err)
}

func TestTruncateMessage(t *testing.T) {
	origMessage := strings.Repeat("this is a long string", 300)
	origFCMMessage := &messaging.Message{
		Topic: "mytopic",
		Data: map[string]string{
			"id":       "abcdefg",
			"time":     "1641324761",
			"event":    "message",
			"topic":    "mytopic",
			"priority": "0",
			"tags":     "",
			"title":    "",
			"message":  origMessage,
		},
		Android: &messaging.AndroidConfig{
			Priority: "high",
		},
	}
	origMessageLength := len(origFCMMessage.Data["message"])
	serializedOrigFCMMessage, _ := json.Marshal(origFCMMessage)
	require.Greater(t, len(serializedOrigFCMMessage), messageLimit) // Pre-condition

	truncatedFCMMessage := TruncateMessage(origFCMMessage)
	truncatedMessageLength := len(truncatedFCMMessage.Data["message"])
	serializedTruncatedFCMMessage, _ := json.Marshal(truncatedFCMMessage)
	require.Equal(t, messageLimit, len(serializedTruncatedFCMMessage))
	require.Equal(t, "1", truncatedFCMMessage.Data["truncated"])
	require.NotEqual(t, origMessageLength, truncatedMessageLength)
}

func TestTruncateMessage_NotTooLong(t *testing.T) {
	origMessage := "not really a long string"
	origFCMMessage := &messaging.Message{
		Topic: "mytopic",
		Data: map[string]string{
			"id":       "abcdefg",
			"time":     "1641324761",
			"event":    "message",
			"topic":    "mytopic",
			"priority": "0",
			"tags":     "",
			"title":    "",
			"message":  origMessage,
		},
	}
	origMessageLength := len(origFCMMessage.Data["message"])
	serializedOrigFCMMessage, _ := json.Marshal(origFCMMessage)
	require.LessOrEqual(t, len(serializedOrigFCMMessage), messageLimit) // Pre-condition

	notTruncatedFCMMessage := TruncateMessage(origFCMMessage)
	notTruncatedMessageLength := len(notTruncatedFCMMessage.Data["message"])
	serializedNotTruncatedFCMMessage, _ := json.Marshal(notTruncatedFCMMessage)
	require.Equal(t, origMessageLength, notTruncatedMessageLength)
	require.Equal(t, len(serializedOrigFCMMessage), len(serializedNotTruncatedFCMMessage))
	require.Equal(t, "", notTruncatedFCMMessage.Data["truncated"])
}

// TestToDeviceMessage_Golden pins the exact payload of every kind of message on both platforms, so that
// changes to how the payloads are built cannot change them unnoticed. To accept an intended change, run
// with NTFY_UPDATE_GOLDEN=1 and review the diff of the golden file.
func TestToDeviceMessage_Golden(t *testing.T) {
	actual := make(map[string]any)
	for name, m := range goldenMessages() {
		for _, platform := range []string{device.PlatformAndroid, device.PlatformIOS} {
			key := fmt.Sprintf("%s/%s", name, platform)
			fbm, err := toDeviceMessage(m, platform, testBaseURL)
			if err != nil {
				actual[key] = fmt.Sprintf("error: %s", err.Error())
				continue
			}
			actual[key] = goldenValue(t, fbm)
			// The JSON replaces a character that a byte cut split, so the exact body bytes are pinned separately
			if fbm.APNS != nil && fbm.APNS.Payload.Aps.Alert != nil {
				actual[key+"/body_hex_tail"] = fmt.Sprintf("%d:%x", len(fbm.APNS.Payload.Aps.Alert.Body), tail(fbm.APNS.Payload.Aps.Alert.Body))
			} else if fbm.Data != nil {
				actual[key+"/body_hex_tail"] = fmt.Sprintf("%d:%x", len(fbm.Data["message"]), tail(fbm.Data["message"]))
			}
		}
		actual[fmt.Sprintf("%s/is_device_event", name)] = isDeviceEvent(m.Event)
	}
	b, err := json.MarshalIndent(actual, "", "  ")
	require.Nil(t, err)
	if os.Getenv("NTFY_UPDATE_GOLDEN") != "" {
		require.Nil(t, os.MkdirAll(filepath.Dir(goldenFile), 0755))
		require.Nil(t, os.WriteFile(goldenFile, append(b, '\n'), 0644))
	}
	expected, err := os.ReadFile(goldenFile)
	require.Nil(t, err)
	require.Equal(t, strings.TrimSpace(string(expected)), string(b))
}

// goldenValue returns the message itself, or its hash if it is long, to keep the golden file small
func goldenValue(t *testing.T, fbm *messaging.Message) any {
	b, err := json.Marshal(fbm)
	require.Nil(t, err)
	if len(b) <= 1500 {
		return fbm
	}
	return fmt.Sprintf("%d bytes, sha256 %x", len(b), sha256.Sum256(b))
}

// tail returns the last bytes of a string
func tail(s string) string {
	return s[max(0, len(s)-8):]
}

// goldenMessages returns one message per case worth pinning: every device event, every priority, every
// optional field, and bodies around and beyond the FCM size limit
func goldenMessages() map[string]*model.Message {
	newMessage := func(event string, change func(m *model.Message)) *model.Message {
		m := &model.Message{
			ID:    "msgid0000001",
			Time:  1700000000,
			Event: event,
			Topic: "mytopic",
		}
		change(m)
		return m
	}
	full := func(m *model.Message) {
		m.SequenceID = "seq-1"
		m.Title = "A \"quoted\" title <&> ü"
		m.Message = "Line 1\nLine 2 with \"quotes\", <tags> & äöü \U0001F600"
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
	messages := map[string]*model.Message{
		"message_minimal": newMessage(model.MessageEvent, func(m *model.Message) { m.Message = "hi" }),
		"message_empty":   newMessage(model.MessageEvent, func(m *model.Message) {}),
		"message_full":    newMessage(model.MessageEvent, full),
		"message_title_only": newMessage(model.MessageEvent, func(m *model.Message) {
			m.Title = "Only a title"
		}),
		"poll_request": newMessage(model.PollRequestEvent, func(m *model.Message) {
			m.Topic = fmt.Sprintf("%x", sha256.Sum256([]byte("https://ntfy.example.com/mytopic")))
			m.Message = "New message"
			m.PollID = "poll1"
		}),
		"poll_request_full":  newMessage(model.PollRequestEvent, full), // Not sent today, but pins which fields are used
		"poll_request_empty": newMessage(model.PollRequestEvent, func(m *model.Message) {}),
		"delete": newMessage(model.MessageDeleteEvent, func(m *model.Message) {
			m.SequenceID = "seq-1"
		}),
		"delete_full": newMessage(model.MessageDeleteEvent, full),
		"clear": newMessage(model.MessageClearEvent, func(m *model.Message) {
			m.SequenceID = "seq-1"
		}),
		"clear_full":     newMessage(model.MessageClearEvent, full),
		"keepalive":      newMessage(model.KeepaliveEvent, func(m *model.Message) {}),
		"keepalive_full": newMessage(model.KeepaliveEvent, full),
		"open":           newMessage(model.OpenEvent, func(m *model.Message) {}),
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
		"umlaut":  "ü",          // Two bytes
		"emoji":   "\U0001F600", // Four bytes, cut in the middle by a byte cut
		"newline": "line\n",     // Mixed
	}
	for bodyName, unit := range bodies {
		for _, length := range []int{3000, 3500, 3700, 3800, 3900, 4000, 4100, 5000, 10000} {
			name := fmt.Sprintf("message_long_%s_%d", bodyName, length)
			messages[name] = newMessage(model.MessageEvent, func(m *model.Message) {
				m.Message = strings.Repeat(unit, length/len(unit)+1)[:length/len(unit)*len(unit)]
			})
			messages[name+"_full"] = newMessage(model.MessageEvent, func(m *model.Message) {
				full(m)
				m.Message = strings.Repeat(unit, length/len(unit)+1)[:length/len(unit)*len(unit)]
			})
		}
	}
	messages["message_long_title"] = newMessage(model.MessageEvent, func(m *model.Message) {
		m.Title = strings.Repeat("t", 5000)
		m.Message = "short"
	})
	messages["message_long_title_and_body"] = newMessage(model.MessageEvent, func(m *model.Message) {
		m.Title = strings.Repeat("t", 3000)
		m.Message = strings.Repeat("m", 3000)
	})
	messages["message_long_click"] = newMessage(model.MessageEvent, func(m *model.Message) {
		m.Click = "https://example.com/" + strings.Repeat("c", 5000)
		m.Message = "short"
	})
	return messages
}

func TestToDeviceMessage_RejectsOtherPlatforms(t *testing.T) {
	_, err := toDeviceMessage(model.NewDefaultMessage("mytopic", "hi"), "windows", testBaseURL)
	require.NotNil(t, err)
}

func TestAPNSCollapseID(t *testing.T) {
	a := model.NewDefaultMessage("topic-a", "hi")
	a.SequenceID = "status"
	b := model.NewDefaultMessage("topic-b", "hi")
	b.SequenceID = "status"
	update := model.NewDefaultMessage("topic-a", "hi again")
	update.SequenceID = "status"
	other := model.NewDefaultMessage("topic-a", "hi")

	require.Equal(t, APNSCollapseID(a), APNSCollapseID(update))   // An update replaces the message it updates
	require.NotEqual(t, APNSCollapseID(a), APNSCollapseID(b))     // Not the same sequence ID on another topic
	require.NotEqual(t, APNSCollapseID(a), APNSCollapseID(other)) // No sequence ID: by message ID
	require.NotContains(t, APNSCollapseID(a), "status")           // Does not give away the sequence ID
	require.Len(t, APNSCollapseID(a), 64)                         // The APNs limit
}
