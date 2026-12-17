// Package firebase sends messages to the devices registered for per-device Firebase delivery (see the
// device package): one send per device (by FID), on a pool of workers
package firebase

import (
	"heckel.io/ntfy/v2/user"
)

const (
	tag = "firebase"
)

// Results of a send to a device, the "result" label of the device sends metric
const (
	ResultOK                  = "ok"
	ResultUnregistered        = "unregistered"     // 404 UNREGISTERED: the app is gone
	ResultInvalidFID          = "invalid_fid"      // 400 INVALID_ARGUMENT naming the FID (or registration token)
	ResultInvalidArgument     = "invalid_argument" // 400 INVALID_ARGUMENT otherwise: a bug in our payload
	ResultSenderIDMismatch    = "sender_id_mismatch"
	ResultQuotaExceeded       = "quota_exceeded"        // Project-wide 429: everyone pauses
	ResultDeviceQuotaExceeded = "device_quota_exceeded" // Per-device 429: only this device waits
	ResultUnavailable         = "unavailable"
	ResultInternal            = "internal"
	ResultThirdPartyAuth      = "third_party_auth" // APNs credentials
	ResultOther               = "other"
	ResultDropped             = "dropped" // Not sent: the worker's queue was full
	ResultExpired             = "expired" // Not sent: queued for longer than fanoutJobTTL
	ResultSkipped             = "skipped" // Not sent: the device is waiting out a 429, or the fanout closed while paused
)

// Users looks up the user of a device and checks its access to a topic; user.Manager implements it
type Users interface {
	UserByID(id string) (*user.User, error)
	Authorize(u *user.User, topic string, perm user.Permission) error
}
