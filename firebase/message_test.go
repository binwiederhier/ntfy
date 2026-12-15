//go:build !nofirebase

package firebase

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"firebase.google.com/go/v4/messaging"
	"github.com/stretchr/testify/require"
	"heckel.io/ntfy/v2/device"
	"heckel.io/ntfy/v2/model"
)

const (
	testTokenBaseURL = "https://ntfy.sh"
)

func TestToTokenMessage_Android(t *testing.T) {
	m := model.NewDefaultMessage("_phil", "Front door opened")
	m.Title = "Door"
	m.Priority = 4
	fbm, err := toTokenMessage(m, newTestTarget(device.PlatformAndroid), testTokenBaseURL)
	require.Nil(t, err)
	require.Equal(t, "token1", fbm.Token)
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

func TestToTokenMessage_IOS(t *testing.T) {
	m := model.NewDefaultMessage("backups-alerts", "/var at 98%")
	m.Title = "Disk full"
	m.Priority = 5
	m.SequenceID = "seq1"
	fbm, err := toTokenMessage(m, newTestTarget(device.PlatformIOS), testTokenBaseURL)
	require.Nil(t, err)
	require.Equal(t, "token1", fbm.Token)
	require.Nil(t, fbm.Android)
	require.Nil(t, fbm.Data)
	require.Equal(t, map[string]string{
		"apns-push-type":   "alert",
		"apns-priority":    "10",
		"apns-collapse-id": "seq1",
	}, fbm.APNS.Headers)
	aps := fbm.APNS.Payload.Aps
	require.Equal(t, &messaging.ApsAlert{
		Title: "Disk full",
		Body:  "/var at 98%",
	}, aps.Alert)
	require.True(t, aps.MutableContent)
	require.Equal(t, "default", aps.Sound)
	require.Equal(t, fmt.Sprintf("%x", sha256.Sum256([]byte(testTokenBaseURL+"/backups-alerts"))), aps.ThreadID)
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

func TestToTokenMessage_IOSPresentation(t *testing.T) {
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
		fbm, err := toTokenMessage(m, newTestTarget(device.PlatformIOS), testTokenBaseURL)
		require.Nil(t, err)
		aps := fbm.APNS.Payload.Aps
		name := fmt.Sprintf("priority %d", tc.priority)
		require.Equal(t, tc.level, aps.CustomData["interruption-level"], name)
		require.Equal(t, tc.sound, aps.Sound, name)
		require.Equal(t, tc.relevance, aps.CustomData["relevance-score"], name)
		require.Equal(t, m.ID, fbm.APNS.Headers["apns-collapse-id"], name) // No sequence ID: the message ID
	}
}

func TestToTokenMessage_IOSTruncated(t *testing.T) {
	m := model.NewDefaultMessage("mytopic", strings.Repeat("x", 5000))
	fbm, err := toTokenMessage(m, newTestTarget(device.PlatformIOS), testTokenBaseURL)
	require.Nil(t, err)
	b, err := json.Marshal(fbm)
	require.Nil(t, err)
	require.LessOrEqual(t, len(b), messageLimit)
	require.Equal(t, "1", fbm.APNS.Payload.CustomData["truncated"])
	require.Greater(t, len(fbm.APNS.Payload.Aps.Alert.Body), 3000)
}

func TestToTokenMessage_AndroidTruncated(t *testing.T) {
	m := model.NewDefaultMessage("mytopic", strings.Repeat("x", 5000))
	fbm, err := toTokenMessage(m, newTestTarget(device.PlatformAndroid), testTokenBaseURL)
	require.Nil(t, err)
	b, err := json.Marshal(fbm)
	require.Nil(t, err)
	require.LessOrEqual(t, len(b), messageLimit)
	require.Equal(t, "1", fbm.Data["truncated"])
}

func TestToTokenMessage_Delete(t *testing.T) {
	m := model.NewActionMessage(model.MessageDeleteEvent, "mytopic", "seq1")
	fbm, err := toTokenMessage(m, newTestTarget(device.PlatformAndroid), testTokenBaseURL)
	require.Nil(t, err)
	require.Equal(t, "message_delete", fbm.Data["event"])
	require.Equal(t, "seq1", fbm.Data["sequence_id"])

	fbm, err = toTokenMessage(m, newTestTarget(device.PlatformIOS), testTokenBaseURL)
	require.Nil(t, err)
	require.Equal(t, "background", fbm.APNS.Headers["apns-push-type"])
	require.True(t, fbm.APNS.Payload.Aps.ContentAvailable)
	require.Nil(t, fbm.APNS.Payload.Aps.Alert)
	require.Equal(t, "message_delete", fbm.APNS.Payload.CustomData["event"])
	require.Equal(t, "seq1", fbm.APNS.Payload.CustomData["sequence_id"])
}

func TestToTokenMessage_PollRequest(t *testing.T) {
	// A poll request forwarded from a self-hosted server: the topic is already sha256(topic URL)
	topic := fmt.Sprintf("%x", sha256.Sum256([]byte("https://ntfy.example.com/mytopic")))
	m := model.NewPollRequestMessage(topic, "poll1")
	fbm, err := toTokenMessage(m, newTestTarget(device.PlatformIOS), testTokenBaseURL)
	require.Nil(t, err)
	require.Equal(t, topic, fbm.APNS.Payload.Aps.ThreadID)
	require.Equal(t, "New message", fbm.APNS.Payload.Aps.Alert.Body)
	require.Equal(t, "poll_request", fbm.APNS.Payload.CustomData["event"])
	require.Equal(t, "poll1", fbm.APNS.Payload.CustomData["poll_id"])
}

func TestToTokenMessage_IgnoresOtherEvents(t *testing.T) {
	fbm, err := toTokenMessage(model.NewKeepaliveMessage("mytopic"), newTestTarget(device.PlatformIOS), testTokenBaseURL)
	require.Nil(t, err)
	require.Nil(t, fbm)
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

func newTestTarget(platform string) *device.Target {
	return &device.Target{
		DeviceID: "d_abcdefghijklmnopqrstuvwx",
		FCMToken: "token1",
		Platform: platform,
	}
}
