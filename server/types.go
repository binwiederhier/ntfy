package server

import (
	"net/http"

	"heckel.io/ntfy/v2/cluster"
	"heckel.io/ntfy/v2/model"
	"heckel.io/ntfy/v2/user"
	"heckel.io/ntfy/v2/util"
)

// publishMessage is used as input when publishing as JSON
type publishMessage struct {
	Topic      string         `json:"topic"`
	SequenceID string         `json:"sequence_id"`
	Title      string         `json:"title"`
	Message    string         `json:"message"`
	Priority   int            `json:"priority"`
	Tags       []string       `json:"tags"`
	Click      string         `json:"click"`
	Icon       string         `json:"icon"`
	Actions    []model.Action `json:"actions"`
	Attach     string         `json:"attach"`
	Markdown   bool           `json:"markdown"`
	Filename   string         `json:"filename"`
	Email      string         `json:"email"`
	Call       string         `json:"call"`
	Cache      string         `json:"cache"`    // use string as it defaults to true (or use &bool instead)
	Firebase   string         `json:"firebase"` // use string as it defaults to true (or use &bool instead)
	Delay      string         `json:"delay"`
	Timezone   string         `json:"timezone"`
}

// dispatchOpts selects which delivery targets fire for a published message, beyond delivery
// to local subscribers (see Server.dispatch)
type dispatchOpts struct {
	firebase bool   // Send to Firebase (if configured)
	email    string // Send an email to this address (if a mailer is configured)
	call     string // Call this phone number (if Twilio is configured)
	upstream bool   // Forward a poll request to the upstream server (if configured)
	webPush  bool   // Publish to web push endpoints (if configured)
	async    bool   // Deliver to local subscribers in a goroutine, logging errors instead of returning them
}

// messageEncoder is a function that knows how to encode a message
type messageEncoder func(msg *model.Message) (string, error)

type queryFilter struct {
	ID       string
	Message  string
	Title    string
	Tags     []string
	Priority []int
}

func parseQueryFilters(r *http.Request) (*queryFilter, error) {
	idFilter := readParam(r, "x-id", "id")
	messageFilter := readParam(r, "x-message", "message", "m")
	titleFilter := readParam(r, "x-title", "title", "t")
	tagsFilter := util.SplitNoEmpty(readParam(r, "x-tags", "tags", "tag", "ta"), ",")
	priorityFilter := make([]int, 0)
	for _, p := range util.SplitNoEmpty(readParam(r, "x-priority", "priority", "prio", "p"), ",") {
		priority, err := util.ParsePriority(p)
		if err != nil {
			return nil, errHTTPBadRequestPriorityInvalid
		}
		priorityFilter = append(priorityFilter, priority)
	}
	return &queryFilter{
		ID:       idFilter,
		Message:  messageFilter,
		Title:    titleFilter,
		Tags:     tagsFilter,
		Priority: priorityFilter,
	}, nil
}

func (q *queryFilter) Pass(msg *model.Message) bool {
	if msg.Event != model.MessageEvent && msg.Event != model.MessageDeleteEvent && msg.Event != model.MessageClearEvent {
		return true // filters only apply to messages
	} else if q.ID != "" && msg.ID != q.ID {
		return false
	} else if q.Message != "" && msg.Message != q.Message {
		return false
	} else if q.Title != "" && msg.Title != q.Title {
		return false
	}
	messagePriority := msg.Priority
	if messagePriority == 0 {
		messagePriority = 3 // For query filters, default priority (3) is the same as "not set" (0)
	}
	if len(q.Priority) > 0 && !util.Contains(q.Priority, messagePriority) {
		return false
	}
	if len(q.Tags) > 0 && !util.ContainsAll(msg.Tags, q.Tags) {
		return false
	}
	return true
}

// templateMode represents the mode in which templates are used
//
// It can be
// - empty: templating is disabled
// - a boolean string (yes/1/true/no/0/false): inline-templating mode
// - a filename (e.g. grafana): template mode with a file
type templateMode string

// Enabled returns true if templating is enabled
func (t templateMode) Enabled() bool {
	return t != ""
}

// InlineMode returns true if inline-templating mode is enabled
func (t templateMode) InlineMode() bool {
	return t.Enabled() && isBoolValue(string(t))
}

// FileMode returns true if file-templating mode is enabled
func (t templateMode) FileMode() bool {
	return t.Enabled() && !isBoolValue(string(t))
}

// FileName returns the filename if file-templating mode is enabled, or an empty string otherwise
func (t templateMode) FileName() string {
	if t.FileMode() {
		return string(t)
	}
	return ""
}

// templateFile represents a template file with title, message, and priority
// It is used for file-based templates, e.g. grafana, influxdb, etc.
//
// Example YAML:
//
//	  title: "Alert: {{ .Title }}"
//	  message: |
//		   This is a {{ .Type }} alert.
//		   It can be multiline.
//	  priority: '{{ if eq .status "Error" }}5{{ else }}3{{ end }}'
type templateFile struct {
	Title    *string `yaml:"title"`
	Message  *string `yaml:"message"`
	Priority *string `yaml:"priority"`
}

type apiHealthResponse struct {
	Healthy bool         `json:"healthy"`
	Role    cluster.Role `json:"role"`
}

type apiReadyResponse struct {
	Ready    bool         `json:"ready"`
	Role     cluster.Role `json:"role"`
	Draining bool         `json:"draining,omitempty"`
}

type apiVersionResponse struct {
	Version string `json:"version"`
	Commit  string `json:"commit"`
	Date    string `json:"date"`
}

type apiStatsResponse struct {
	Messages     int64   `json:"messages"`
	MessagesRate float64 `json:"messages_rate"` // Average number of messages per second
}

type apiUserAddOrUpdateRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
	Hash     string `json:"hash"`
	Tier     string `json:"tier"` // Tier code; apiTierReset ("-") removes the tier
	Role     string `json:"role"` // Only honored over the admin socket; the network API refuses it (no admins via the API)
}

type apiUserResponse struct {
	Username      string                  `json:"username"`
	Role          string                  `json:"role"`
	Tier          string                  `json:"tier,omitempty"`      // Tier code
	TierName      string                  `json:"tier_name,omitempty"` // Display name, what the CLI prints
	Provisioned   bool                    `json:"provisioned,omitempty"`
	DefaultAccess string                  `json:"default_access,omitempty"` // Only on the "*" (everyone) entry: the server's auth-default-access
	Grants        []*apiUserGrantResponse `json:"grants,omitempty"`
}

type apiUserGrantResponse struct {
	Topic       string `json:"topic"` // This may be a pattern
	Permission  string `json:"permission"`
	Provisioned bool   `json:"provisioned,omitempty"`
}

type apiUserDeleteRequest struct {
	Username string `json:"username"`
}

type apiAccessAllowRequest struct {
	Username   string `json:"username"`
	Topic      string `json:"topic"` // This may be a pattern
	Permission string `json:"permission"`
}

type apiAccessResetRequest struct {
	Username string `json:"username"`
	Topic    string `json:"topic"`
}

type apiUsersTokensAddRequest struct {
	Username string `json:"username"`
	Label    string `json:"label"`
	Expires  int64  `json:"expires"` // Unix seconds; 0 = never
}

type apiUsersTokensDeleteRequest struct {
	Username string `json:"username"`
	Token    string `json:"token"`
}

type apiUserTokenResponse struct {
	Username    string `json:"username"`
	Token       string `json:"token"`
	Label       string `json:"label,omitempty"`
	Expires     int64  `json:"expires"`               // Unix seconds; 0 = never
	LastAccess  int64  `json:"last_access,omitempty"` // Unix seconds; omitted if never used
	LastOrigin  string `json:"last_origin,omitempty"` // IP; omitted if never used
	Provisioned bool   `json:"provisioned,omitempty"`
}

type apiUsersPasswordResetRequest struct {
	Username  string `json:"username"`
	SendEmail bool   `json:"send_email"`
}

type apiUsersEmailPrimaryRequest struct {
	Username string `json:"username"`
	Email    string `json:"email"` // Need not be verified; the admin vouches that it is the user's
}

type apiUsersPasswordResetResponse struct {
	Link  string `json:"link"`
	Email string `json:"email,omitempty"` // Address the link was sent to, if send_email was set
}

// apiAdminTier is used for both requests and responses of the admin tier API. Durations are in seconds.
// The field names match the admin UI branch (user-management), so it can rebase onto this.
type apiAdminTier struct {
	ID                       string `json:"id,omitempty"` // Response only
	Code                     string `json:"code"`
	Name                     string `json:"name"`
	MessagesLimit            int64  `json:"messages_limit"`
	MessagesExpiryDuration   int64  `json:"messages_expiry_duration"`
	EmailsLimit              int64  `json:"emails_limit"`
	CallsLimit               int64  `json:"calls_limit"`
	ReservationsLimit        int64  `json:"reservations_limit"`
	AttachmentFileSizeLimit  int64  `json:"attachment_file_size_limit"`
	AttachmentTotalSizeLimit int64  `json:"attachment_total_size_limit"`
	AttachmentExpiryDuration int64  `json:"attachment_expiry_duration"`
	AttachmentBandwidthLimit int64  `json:"attachment_bandwidth_limit"`
	StripeMonthlyPriceID     string `json:"stripe_monthly_price_id,omitempty"`
	StripeYearlyPriceID      string `json:"stripe_yearly_price_id,omitempty"`
	Users                    int64  `json:"users"` // Response only: number of users on this tier
}

type apiAdminTierDeleteRequest struct {
	Code string `json:"code"`
}

type apiAccountCreateRequest struct {
	Username    string `json:"username"`
	Password    string `json:"password"`
	Email       string `json:"email"`        // Optional; if set (and SMTP configured), a verification link is sent
	AcceptTerms bool   `json:"accept_terms"` // Required if terms-url is set
}

type apiAccountPasswordChangeRequest struct {
	Password    string `json:"password"`
	NewPassword string `json:"new_password"`
}

type apiAccountDeleteRequest struct {
	Password string `json:"password"`
}

type apiAccountTokenIssueRequest struct {
	Label   *string `json:"label"`
	Expires *int64  `json:"expires"` // Unix timestamp
}

type apiAccountTokenUpdateRequest struct {
	Token   string  `json:"token"`
	Label   *string `json:"label"`
	Expires *int64  `json:"expires"` // Unix timestamp
}

type apiAccountTokenResponse struct {
	Token       string `json:"token"`
	Label       string `json:"label,omitempty"`
	LastAccess  int64  `json:"last_access,omitempty"`
	LastOrigin  string `json:"last_origin,omitempty"`
	Expires     int64  `json:"expires,omitempty"`     // Unix timestamp
	Provisioned bool   `json:"provisioned,omitempty"` // True if this token was provisioned by the server config
}

// apiAccountLoginResponse is the body of POST /v1/account/login: it authenticates a
// username-or-email + password, mints a session token, and returns the token together with the
// canonical username (which may differ from the identifier the user typed, e.g. a primary email).
type apiAccountLoginResponse struct {
	Token    string `json:"token"`
	Username string `json:"username"`
}

type apiAccountPhoneNumberVerifyRequest struct {
	Number  string `json:"number"`
	Channel string `json:"channel"`
}

type apiAccountPhoneNumberAddRequest struct {
	Number string `json:"number"`
	Code   string `json:"code"` // Only set when adding a phone number
}

// apiAccountEmailRequest carries an email address for the add/delete/set-primary/resend
// endpoints (all of which identify an email by address in the JSON body). Password is the
// caller's current password, required by add, delete and set-primary (GHSA-p5hf-29w6-882v).
type apiAccountEmailRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

// apiAccountEmailVerifyRequest carries the raw magic-link token submitted (unauthenticated)
// from the verification landing page.
type apiAccountEmailVerifyRequest struct {
	Token string `json:"token"`
}

// apiAccountPasswordResetRequest is the body of the (unauthenticated) reset-request endpoint.
// The identifier is a username or a primary email address.
type apiAccountPasswordResetRequest struct {
	Identifier string `json:"identifier"`
}

// apiAccountPasswordResetConfirmRequest is the body of the (unauthenticated) reset-confirm
// endpoint, submitted from the set-new-password landing page.
type apiAccountPasswordResetConfirmRequest struct {
	Token    string `json:"token"`
	Password string `json:"password"`
}

type apiAccountTier struct {
	Code string `json:"code"`
	Name string `json:"name"`
}

type apiAccountLimits struct {
	Basis                    string `json:"basis,omitempty"` // "ip" or "tier"
	Messages                 int64  `json:"messages"`
	MessagesExpiryDuration   int64  `json:"messages_expiry_duration"`
	Emails                   int64  `json:"emails"`
	Calls                    int64  `json:"calls"`
	Reservations             int64  `json:"reservations"`
	AttachmentTotalSize      int64  `json:"attachment_total_size"`
	AttachmentFileSize       int64  `json:"attachment_file_size"`
	AttachmentExpiryDuration int64  `json:"attachment_expiry_duration"`
	AttachmentBandwidth      int64  `json:"attachment_bandwidth"`
}

type apiAccountStats struct {
	Messages                     int64 `json:"messages"`
	MessagesRemaining            int64 `json:"messages_remaining"`
	Emails                       int64 `json:"emails"`
	EmailsRemaining              int64 `json:"emails_remaining"`
	Calls                        int64 `json:"calls"`
	CallsRemaining               int64 `json:"calls_remaining"`
	Reservations                 int64 `json:"reservations"`
	ReservationsRemaining        int64 `json:"reservations_remaining"`
	AttachmentTotalSize          int64 `json:"attachment_total_size"`
	AttachmentTotalSizeRemaining int64 `json:"attachment_total_size_remaining"`
	ResetAt                      int64 `json:"reset_at"` // Unix seconds: when the daily counts start over (see limit.Service.ResetAt)
}

type apiAccountReservation struct {
	Topic    string `json:"topic"`
	Everyone string `json:"everyone"`
}

// apiAccountEmailInfo describes one email address on the account, as returned by GET /v1/account.
// Verified addresses have pending=false; exactly one verified address may be primary (the
// recovery email). Pending addresses are awaiting a magic-link click and are never primary.
type apiAccountEmailInfo struct {
	Address string `json:"address"`
	Primary bool   `json:"primary,omitempty"`
	Pending bool   `json:"pending,omitempty"`
}

type apiAccountBilling struct {
	Customer     bool   `json:"customer"`
	Subscription bool   `json:"subscription"`
	Status       string `json:"status,omitempty"`
	Interval     string `json:"interval,omitempty"`
	PaidUntil    int64  `json:"paid_until,omitempty"`
	CancelAt     int64  `json:"cancel_at,omitempty"`
}

type apiAccountResponse struct {
	Username      string                     `json:"username"`
	Role          string                     `json:"role,omitempty"`
	SyncTopic     string                     `json:"sync_topic,omitempty"`
	Provisioned   bool                       `json:"provisioned,omitempty"`
	Language      string                     `json:"language,omitempty"`
	DateFormat    string                     `json:"date_format,omitempty"`
	TimeFormat    string                     `json:"time_format,omitempty"`
	Notification  *user.NotificationPrefs    `json:"notification,omitempty"`
	Subscriptions []*user.Subscription       `json:"subscriptions,omitempty"`
	Reservations  []*apiAccountReservation   `json:"reservations,omitempty"`
	Tokens        []*apiAccountTokenResponse `json:"tokens,omitempty"`
	PhoneNumbers  []string                   `json:"phone_numbers,omitempty"`
	Emails        []*apiAccountEmailInfo     `json:"emails,omitempty"`
	Tier          *apiAccountTier            `json:"tier,omitempty"`
	Limits        *apiAccountLimits          `json:"limits,omitempty"`
	Stats         *apiAccountStats           `json:"stats,omitempty"`
	Billing       *apiAccountBilling         `json:"billing,omitempty"`
}

type apiAccountReservationRequest struct {
	Topic    string `json:"topic"`
	Everyone string `json:"everyone"`
}

type apiConfigResponse struct {
	BaseURL             string   `json:"base_url"`
	AppRoot             string   `json:"app_root"`
	EnableLogin         bool     `json:"enable_login"`
	RequireLogin        bool     `json:"require_login"`
	EnableSignup        bool     `json:"enable_signup"`
	EnablePayments      bool     `json:"enable_payments"`
	EnableCalls         bool     `json:"enable_calls"`
	EnableEmails        bool     `json:"enable_emails"`
	EnableResetPassword bool     `json:"enable_reset_password"`
	EnableReservations  bool     `json:"enable_reservations"`
	EnableWebPush       bool     `json:"enable_web_push"`
	BillingContact      string   `json:"billing_contact"`
	TermsURL            string   `json:"terms_url"`
	PrivacyURL          string   `json:"privacy_url"`
	LegalNoticeURL      string   `json:"legal_notice_url"`
	WebPushPublicKey    string   `json:"web_push_public_key"`
	DisallowedTopics    []string `json:"disallowed_topics"`
	ConfigHash          string   `json:"config_hash"`
}

type apiAccountBillingPrices struct {
	Month int64 `json:"month"`
	Year  int64 `json:"year"`
}

type apiAccountBillingTier struct {
	Code   string                   `json:"code,omitempty"`
	Name   string                   `json:"name,omitempty"`
	Prices *apiAccountBillingPrices `json:"prices,omitempty"`
	Limits *apiAccountLimits        `json:"limits"`
}

type apiAccountBillingSubscriptionCreateResponse struct {
	RedirectURL string `json:"redirect_url"`
}

type apiAccountBillingSubscriptionChangeRequest struct {
	Tier     string `json:"tier"`
	Interval string `json:"interval"`
}

type apiAccountBillingPortalRedirectResponse struct {
	RedirectURL string `json:"redirect_url"`
}

type apiAccountSyncTopicResponse struct {
	Event string `json:"event"`
}

type apiSuccessResponse struct {
	Success bool `json:"success"`
}

func newSuccessResponse() *apiSuccessResponse {
	return &apiSuccessResponse{
		Success: true,
	}
}

type apiStripeSubscriptionUpdatedEvent struct {
	ID               string `json:"id"`
	Customer         string `json:"customer"`
	Status           string `json:"status"`
	CurrentPeriodEnd int64  `json:"current_period_end"`
	CancelAt         int64  `json:"cancel_at"`
	Items            *struct {
		Data []*struct {
			Price *struct {
				ID        string `json:"id"`
				Recurring *struct {
					Interval string `json:"interval"`
				} `json:"recurring"`
			} `json:"price"`
		} `json:"data"`
	} `json:"items"`
}

type apiStripeSubscriptionDeletedEvent struct {
	ID       string `json:"id"`
	Customer string `json:"customer"`
}

type apiDeviceRequest struct {
	ID       string             `json:"id,omitempty"`
	FID      string             `json:"fid"`
	Platform string             `json:"platform"`
	Version  string             `json:"version"`
	Delivery string             `json:"delivery,omitempty"` // What the app does: "topic" (default) or "device"
	Topics   []*apiDeviceTopic  `json:"topics"`
	Received *apiDeviceReceived `json:"received,omitempty"` // Sums over the last 24 hours, see device.Received
}

type apiDeviceReceived struct {
	Topic  int `json:"topic"`
	Device int `json:"device"`
}

type apiDeviceTopic struct {
	Topic string `json:"topic"`
}

type apiDeviceResponse struct {
	Success           bool                      `json:"success"`
	ID                string                    `json:"id"`
	RequestedDelivery string                    `json:"requested_delivery"` // What the server wants: "topic" or "device"
	Rejected          []*apiDeviceRejectedTopic `json:"rejected"`
}

type apiDeviceRejectedTopic struct {
	Topic string `json:"topic"`
	Code  int    `json:"code"`
}

type apiWebPushUpdateSubscriptionRequest struct {
	Endpoint string   `json:"endpoint"`
	Auth     string   `json:"auth"`
	P256dh   string   `json:"p256dh"`
	Topics   []string `json:"topics"`
}

// List of possible Web Push events (see sw.js)
const (
	webPushMessageEvent  = "message"
	webPushExpiringEvent = "subscription_expiring"
)

type webPushPayload struct {
	Event          string         `json:"event"`
	SubscriptionID string         `json:"subscription_id"`
	Message        *model.Message `json:"message"`
}

func newWebPushPayload(subscriptionID string, message *model.Message) *webPushPayload {
	return &webPushPayload{
		Event:          webPushMessageEvent,
		SubscriptionID: subscriptionID,
		Message:        message,
	}
}

type webPushControlMessagePayload struct {
	Event string `json:"event"`
}

func newWebPushSubscriptionExpiringPayload() *webPushControlMessagePayload {
	return &webPushControlMessagePayload{
		Event: webPushExpiringEvent,
	}
}

// https://developer.mozilla.org/en-US/docs/Web/Manifest
type webManifestResponse struct {
	Name            string                 `json:"name"`
	Description     string                 `json:"description"`
	ShortName       string                 `json:"short_name"`
	Scope           string                 `json:"scope"`
	StartURL        string                 `json:"start_url"`
	Display         string                 `json:"display"`
	BackgroundColor string                 `json:"background_color"`
	ThemeColor      string                 `json:"theme_color"`
	Icons           []*webManifestIcon     `json:"icons"`
	ShareTarget     webManifestShareTarget `json:"share_target"`
}

type webManifestShareTarget struct {
	Action  string                 `json:"action"`
	Method  string                 `json:"method"`
	Enctype string                 `json:"enctype"`
	Params  webManifestShareParams `json:"params"`
}

type webManifestShareParams struct {
	Title string `json:"title"`
	Text  string `json:"text"`
	URL   string `json:"url"`
}

type webManifestIcon struct {
	SRC   string `json:"src"`
	Sizes string `json:"sizes"`
	Type  string `json:"type"`
}
