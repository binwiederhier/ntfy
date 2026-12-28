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
	DeliveryTopic  = "topic"
	DeliveryDevice = "device"
)

// What a device received over the last 24 hours, by FCM path, as counted by CountGroups
const (
	ReceivedNone       = "none"
	ReceivedTopic      = "topic"  // Only FCM topic messages
	ReceivedDevice     = "device" // Only messages to the device's FID
	ReceivedBoth       = "both"
	ReceivedUnreported = "unreported" // The app sent no counts (e.g. an old version), or only a probe touched the row
)

// Errors returned by the store
var (
	ErrNotFound = errors.New("device not found")      // Update: the device was deleted since the caller's Lookup
	ErrExists   = errors.New("device already exists") // Create, Update: another registration took the FID meanwhile
)

// Device is a registered app install, identified by its server-generated ID
type Device struct {
	ID                string
	FID               string
	Platform          string
	Version           string
	UserID            string
	LastIP            string
	RequestedDelivery string // Only used when the row is created; a registration never overwrites it
	Delivery          string
	Topics            []string
	Received          *Received // Nil if the app did not report it
}

// Received counts the FCM messages the app got over the last 24 hours by FCM path, so a flip from FCM topics to device
// delivery shows whether pushes still arrive
type Received struct {
	Topic  int // FCM topic message
	Device int // FCM message to the device's FID
}

// Target is a device registered for a topic, as read by the Firebase service. The user fields are those that read
// access depends on; they are empty for anonymous devices, and for devices whose user is gone or deleted.
type Target struct {
	DeviceID      string
	FID           string
	Platform      string
	UserID        string
	UserName      string
	UserRole      string
	UserSyncTopic string
}

// GroupCount is the number of devices that share all of these fields, as counted by CountGroups
type GroupCount struct {
	Platform          string
	Version           string
	RequestedDelivery string
	Delivery          string
	Active            bool   // Registered since the given time, so Received is current
	New               bool   // Created since the given time
	Received          string // ReceivedNone, ReceivedTopic, ReceivedDevice, ReceivedBoth or ReceivedUnreported
	Count             int
}

// Context returns the logging context for the device; the ID and FID are secrets, so only prefixes are logged
func (d *Device) Context() log.Context {
	return map[string]any{
		"device_id":       maskSecret(d.ID),
		"device_platform": d.Platform,
		"device_version":  d.Version,
		"device_user_id":  d.UserID,
		"device_topics":   len(d.Topics),
	}
}

// Context returns the logging context for the target; the ID and FID are secrets, so only prefixes are logged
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
