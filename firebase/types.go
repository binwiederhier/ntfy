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
	ResultInvalidFID          = "invalid_fid"      // 400 INVALID_ARGUMENT naming the send target
	ResultInvalidArgument     = "invalid_argument" // 400 INVALID_ARGUMENT otherwise: a bug in our payload
	ResultSenderIDMismatch    = "sender_id_mismatch"
	ResultQuotaExceeded       = "quota_exceeded"        // Project-wide 429
	ResultDeviceQuotaExceeded = "device_quota_exceeded" // Per-device 429
	ResultUnavailable         = "unavailable"
	ResultInternal            = "internal"
	ResultThirdPartyAuth      = "third_party_auth" // APNs credentials
	ResultOther               = "other"
	ResultDropped             = "dropped" // Not sent: the worker's queue was full
	ResultExpired             = "expired" // Not sent: queued for longer than jobTTL
)

// Users checks a device user's access to a topic; user.Manager implements it
type Users interface {
	Authorize(u *user.User, topic string, perm user.Permission) error
}
