package fcm

import (
	"encoding/json"
)

// Error codes of FCM, see https://firebase.google.com/docs/reference/fcm/rest/v1/ErrorCode
const (
	CodeUnregistered        = "UNREGISTERED"
	CodeInvalidArgument     = "INVALID_ARGUMENT"
	CodeSenderIDMismatch    = "SENDER_ID_MISMATCH"
	CodeQuotaExceeded       = "QUOTA_EXCEEDED"
	CodeUnavailable         = "UNAVAILABLE"
	CodeInternal            = "INTERNAL"
	CodeThirdPartyAuthError = "THIRD_PARTY_AUTH_ERROR"
	CodeAPNSAuthError       = "APNS_AUTH_ERROR"
)

// Keys of the APNs payload, see APNSPayload and Aps
const (
	apnsAps             = "aps"
	apsAlert            = "alert"
	apsContentAvailable = "content-available"
	apsMutableContent   = "mutable-content"
	apsSound            = "sound"
	apsThreadID         = "thread-id"
)

// Message is an FCM message, with the fields that ntfy sets. It must have either a topic or a FID.
type Message struct {
	Topic   string            `json:"topic,omitempty"`
	Data    map[string]string `json:"data,omitempty"`
	Android *AndroidConfig    `json:"android,omitempty"`
	APNS    *APNSConfig       `json:"apns,omitempty"`
	FID     string            `json:"fid,omitempty"`
}

// AndroidConfig holds the options of a message for Android devices
type AndroidConfig struct {
	Priority string `json:"priority,omitempty"` // "normal" or "high"
}

// APNSConfig holds the options of a message for iOS devices, passed on to APNs
type APNSConfig struct {
	Headers map[string]string `json:"headers,omitempty"`
	Payload *APNSPayload      `json:"payload,omitempty"`
}

// APNSPayload is the APNs payload: the aps dictionary, with the custom data next to it
type APNSPayload struct {
	Aps        *Aps
	CustomData map[string]any
}

// MarshalJSON puts the custom data next to the aps dictionary
func (p *APNSPayload) MarshalJSON() ([]byte, error) {
	fields := map[string]any{
		apnsAps: p.Aps,
	}
	for k, v := range p.CustomData {
		fields[k] = v
	}
	return json.Marshal(fields)
}

// Aps is the aps dictionary of an APNs payload; the custom data are other keys of it
type Aps struct {
	Alert            *ApsAlert
	ContentAvailable bool
	MutableContent   bool
	Sound            string
	ThreadID         string
	CustomData       map[string]any
}

// MarshalJSON leaves out what is not set, and puts the custom data next to the other keys
func (a *Aps) MarshalJSON() ([]byte, error) {
	fields := make(map[string]any)
	if a.Alert != nil {
		fields[apsAlert] = a.Alert
	}
	if a.ContentAvailable {
		fields[apsContentAvailable] = 1
	}
	if a.MutableContent {
		fields[apsMutableContent] = 1
	}
	if a.Sound != "" {
		fields[apsSound] = a.Sound
	}
	if a.ThreadID != "" {
		fields[apsThreadID] = a.ThreadID
	}
	for k, v := range a.CustomData {
		fields[k] = v
	}
	return json.Marshal(fields)
}

// ApsAlert is the alert of an aps dictionary
type ApsAlert struct {
	Title string `json:"title,omitempty"`
	Body  string `json:"body,omitempty"`
}

// sendRequest is the body of a send request
type sendRequest struct {
	ValidateOnly bool     `json:"validate_only,omitempty"`
	Message      *Message `json:"message,omitempty"`
}

// errorResponse is the body of an error response; the FCM error code is in the details
type errorResponse struct {
	Error *errorResponseError `json:"error"`
}

type errorResponseError struct {
	Message string                 `json:"message"`
	Details []*errorResponseDetail `json:"details"`
}

type errorResponseDetail struct {
	Type      string `json:"@type"`
	ErrorCode string `json:"errorCode"`
}

// serviceAccountKey is a service account key file, as downloaded from the Firebase console
type serviceAccountKey struct {
	Type         string `json:"type"`
	ProjectID    string `json:"project_id"`
	PrivateKeyID string `json:"private_key_id"`
	PrivateKey   string `json:"private_key"`
	ClientEmail  string `json:"client_email"`
	TokenURI     string `json:"token_uri"`
}

// assertionHeader and assertionClaims are the JWT that a service account signs to get an access token
type assertionHeader struct {
	Algorithm string `json:"alg"`
	Type      string `json:"typ"`
	KeyID     string `json:"kid,omitempty"`
}

type assertionClaims struct {
	Issuer   string `json:"iss"`
	Scope    string `json:"scope"`
	Audience string `json:"aud"`
	IssuedAt int64  `json:"iat"`
	Expires  int64  `json:"exp"`
}

// tokenResponse is the answer of the token endpoint
type tokenResponse struct {
	AccessToken string `json:"access_token"`
	ExpiresIn   int64  `json:"expires_in"` // Seconds
}

// Error is an error response of FCM
type Error struct {
	HTTPStatus int
	Code       string // Error code of FCM (see Code*), empty if the response had none
	Message    string
	RetryAfter string // Retry-After header, as sent
	Body       string
}

// Error returns the error message of FCM
func (e *Error) Error() string {
	return e.Message
}
