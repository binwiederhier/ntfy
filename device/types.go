package device

import (
	"errors"

	"heckel.io/ntfy/v2/log"
)

// Platforms a device can register with
const (
	PlatformAndroid = "android"
	PlatformIOS     = "ios"
)

// Delivery paths, as stored in requested_delivery (what ntfy wants) and delivery (what the app does)
const (
	DeliveryTopic = "topic"
	DeliveryToken = "token"
)

// Errors returned by the store
var (
	ErrNotFound = errors.New("device not found")      // Update: the device was deleted since the caller's Lookup
	ErrExists   = errors.New("device already exists") // Create, Update: another registration took the token meanwhile
)

// Device is a registered app install, identified by its server-generated ID
type Device struct {
	ID                string
	FCMToken          string
	Platform          string
	Version           string
	UserID            string
	LastIP            string
	RequestedDelivery string // Only used when the row is created; a registration never overwrites it
	Delivery          string
	Topics            []string
}

// Target is a device registered for a topic, as read by the fanout
type Target struct {
	DeviceID string
	FCMToken string
	Platform string
	UserID   string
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

// Context returns the logging context for the target; the ID and token are secrets, so only prefixes are logged
func (t *Target) Context() log.Context {
	return map[string]any{
		"device_id":       maskSecret(t.DeviceID),
		"device_platform": t.Platform,
		"device_user_id":  t.UserID,
	}
}

func maskSecret(s string) string {
	if len(s) <= 8 {
		return s
	}
	return s[:8] + "..."
}
