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
	ResultOK               = "ok"
	ResultUnregistered     = "unregistered"     // 404 UNREGISTERED: the app is gone
	ResultInvalidArgument  = "invalid_argument" // 400 INVALID_ARGUMENT: our payload, or a malformed FID
	ResultSenderIDMismatch = "sender_id_mismatch"
	ResultQuotaExceeded    = "quota_exceeded" // 429, for the project or one device
	ResultUnavailable      = "unavailable"
	ResultInternal         = "internal"
	ResultThirdPartyAuth   = "third_party_auth" // APNs credentials
	ResultTimeout          = "timeout"          // No answer within sendTimeout
	ResultOther            = "other"
	ResultDropped          = "dropped" // Not sent: the worker's queue was full
	ResultExpired          = "expired" // Not sent: queued for longer than jobTTL
	ResultLimited          = "limited" // Not sent: the publisher's budget had too few sends (see Publisher)
)

// Publisher is the sender of a message, told about FCM's answers that concern it; the server implements it
// per visitor
type Publisher interface {
	// AllowDeviceSends takes n device sends from the publisher's budget if it has them, all or nothing
	AllowDeviceSends(n int) bool

	// QuotaExceeded is called when FCM reports the quota exceeded for one of the publisher's sends
	QuotaExceeded()
}

// Users checks a device user's access to a topic; user.Manager implements it
type Users interface {
	Authorize(u *user.User, topic string, perm user.Permission) error
}
