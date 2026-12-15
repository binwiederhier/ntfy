package device

import "heckel.io/ntfy/v2/log"

// Platforms a device can register with
const (
	PlatformAndroid = "android"
	PlatformIOS     = "ios"
)

// Device is a registered app install, identified by its server-generated ID
type Device struct {
	ID         string
	FCMToken   string
	Platform   string
	Version    string
	UserID     string
	UserToken  string
	LastIP     string
	MutedUntil int64
	FCMTopics  bool
	Topics     []*Topic
}

// Topic is a topic a device is registered for, with its per-topic settings
type Topic struct {
	Topic       string
	MutedUntil  int64
	MinPriority int
}

// Target is a device registered for a topic, as read by the fanout
type Target struct {
	DeviceID        string
	FCMToken        string
	Platform        string
	UserID          string
	MutedUntil      int64
	TopicMutedUntil int64
	MinPriority     int
}

// Context returns the logging context for the device; the ID and token are secrets, so only prefixes are logged
func (d *Device) Context() log.Context {
	return map[string]any{
		"device_id":       maskSecret(d.ID),
		"device_platform": d.Platform,
		"device_version":  d.Version,
		"device_user_id":  d.UserID,
		"device_topics":   len(d.Topics),
	}
}

func maskSecret(s string) string {
	if len(s) <= 8 {
		return s
	}
	return s[:8] + "..."
}
