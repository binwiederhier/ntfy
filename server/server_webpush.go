//go:build !nowebpush

package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/SherClockHolmes/webpush-go"
	"heckel.io/ntfy/v2/log"
	"heckel.io/ntfy/v2/model"
	"heckel.io/ntfy/v2/user"
	"heckel.io/ntfy/v2/util"
	vis "heckel.io/ntfy/v2/visitor" // Aliased: the server has its own visitor type
	wpush "heckel.io/ntfy/v2/webpush"
)

const (
	// WebPushAvailable is a constant used to indicate that WebPush support is available.
	// It can be disabled with the 'nowebpush' build tag.
	WebPushAvailable = true

	webPushTopicSubscribeLimit = 50

	// webPushRequestTimeout bounds a single delivery, so a slow or stalled push service
	// cannot pin connections and goroutines indefinitely
	webPushRequestTimeout = 15 * time.Second

	// webPushResponseDrainLimit caps how much of a push service response body is read before
	// closing it; draining small bodies lets the transport reuse the connection
	webPushResponseDrainLimit = 4096

	// webPushMozillaRecordSize is the record size used for Mozilla push endpoints. Mozilla's
	// autopush may bridge delivery through FCM (Firefox for Android), which base64-encodes the
	// body and limits it to 2744 bytes; padding to the 4096 default makes Mozilla reject the
	// request with HTTP 413 (see #2202). Other push services accept the full record size.
	webPushMozillaRecordSize uint32 = 2744

	// webPushMozillaMaxPayload is the longest message that fits into webPushMozillaRecordSize:
	// webpush-go adds a 16 byte GCM tag, an 86 byte header and a 1 byte delimiter
	webPushMozillaMaxPayload = int(webPushMozillaRecordSize) - 103

	// webPushPayloadSizeLimit caps the JSON payload, so it fits into a single Web Push record. webpush-go pads
	// each record to 4096 bytes, minus the 16-byte AEAD tag, the 1-byte padding delimiter and the 86-byte header
	// (16-byte salt, 4-byte record size, 1-byte key length, 65-byte P-256 public key), which leaves 3993 bytes
	// for the payload. Larger payloads fail with webpush.ErrMaxPadExceeded. The limit is set lower to leave slack.
	webPushPayloadSizeLimit = 3900
)

// webPushHTTPClient is shared across deliveries (connection reuse); it is a var so tests can
// swap in a client with a shorter timeout
var webPushHTTPClient = &http.Client{
	Timeout: webPushRequestTimeout,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse // Push services do not redirect, and a redirect could lead outside the allow-list
	},
}

// webPushSendAllowed checks endpoints again at send time, so subscriptions stored before the allow-list
// was tightened get no requests; a var so tests can deliver to local push services
var webPushSendAllowed = webPushEndpointAllowed

// Host-level allow-list of web push services ntfy will deliver to. Hosts are compared against
// the parsed URL's hostname (the host Go actually dials), never against the raw string, so '?',
// '#' or '@' cannot end the authority early. Suffixes cover instance-specific labels (e.g. the
// "wns2-<region>" prefix on Windows Notification Service hosts). See GHSA-w9hq-5jg7-q4j7 for why
// wildcarding the entire host is insufficient.
var (
	webPushAllowedEndpointHosts = []string{
		"fcm.googleapis.com",
		"jmt17.google.com",
		"updates.push.services.mozilla.com",
		"web.push.apple.com",
	}
	webPushAllowedEndpointHostSuffixes = []string{
		".mozaws.net",
		".notify.windows.com",
	}

	// webPushEndpointHostRegex allows ASCII DNS labels only (no empty labels or trailing dot). Non-ASCII
	// is rejected before lowercasing, since e.g. U+0130 lowercases to "i" but is dialed as punycode.
	webPushEndpointHostRegex = regexp.MustCompile(`^[a-zA-Z0-9-]+(\.[a-zA-Z0-9-]+)*$`)
)

func webPushEndpointAllowed(endpoint string) bool {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || !webPushEndpointHostRegex.MatchString(u.Hostname()) {
		return false
	}
	hostname := strings.ToLower(u.Hostname())
	if slices.Contains(webPushAllowedEndpointHosts, hostname) {
		return true
	}
	for _, suffix := range webPushAllowedEndpointHostSuffixes {
		if strings.HasSuffix(hostname, suffix) {
			return true
		}
	}
	return false
}

// webPushRecordSize returns the record size for a message: Mozilla's bridged connections
// (Firefox on Android) accept at most 2744 bytes, so pad to that instead of the 4096 default.
// Messages too long for that (the body is cut to fit, so this is rare) use the default, which
// desktop Firefox accepts.
func webPushRecordSize(endpoint string, payloadLen int) uint32 {
	if payloadLen <= webPushMozillaMaxPayload && webPushEndpointMozilla(endpoint) {
		return webPushMozillaRecordSize
	}
	return webpush.MaxRecordSize
}

// webPushEndpointMozilla is a var so tests can treat a local server as a Mozilla endpoint
var webPushEndpointMozilla = func(endpoint string) bool {
	u, err := url.Parse(endpoint)
	if err != nil {
		return false
	}
	hostname := strings.ToLower(u.Hostname())
	return hostname == "updates.push.services.mozilla.com" || strings.HasSuffix(hostname, ".mozaws.net")
}

func (s *Server) handleWebPushUpdate(w http.ResponseWriter, r *http.Request, v *visitor) error {
	req, err := readJSONWithLimit[apiWebPushUpdateSubscriptionRequest](r.Body, jsonBodyBytesLimit, false)
	if err != nil || req.Endpoint == "" || req.P256dh == "" || req.Auth == "" {
		return errHTTPBadRequestWebPushSubscriptionInvalid
	} else if !webPushEndpointAllowed(req.Endpoint) {
		return errHTTPBadRequestWebPushEndpointUnknown
	} else if len(req.Topics) > webPushTopicSubscribeLimit {
		return errHTTPBadRequestWebPushTopicCountTooHigh
	}
	topics, err := s.topicsFromIDs(v, req.Topics...)
	if err != nil {
		return err
	}
	if s.userManager != nil {
		u := v.User()
		for _, t := range topics {
			if err := s.userManager.Authorize(u, t.ID, user.PermissionRead); err != nil {
				logvr(v, r).With(t).Err(err).Debug("Access to topic %s not authorized", t.ID)
				return errHTTPForbidden.With(t)
			}
		}
	}
	// Store the masked IP, so the per-subscriber cap covers a whole prefix like all other limits
	subscriberIP := vis.Mask(v.IP(), v.env.limitsConfig)
	if err := s.webPush.UpsertSubscription(req.Endpoint, req.Auth, req.P256dh, v.MaybeUserID(), subscriberIP, req.Topics); errors.Is(err, wpush.ErrWebPushSubscriptionNotOwned) {
		logvr(v, r).Tag(tagWebPush).Debug("Web push subscription for endpoint belongs to another browser or user")
		return errHTTPForbidden
	} else if err != nil {
		return err
	}
	return s.writeJSON(w, newSuccessResponse())
}

func (s *Server) handleWebPushDelete(w http.ResponseWriter, r *http.Request, v *visitor) error {
	req, err := readJSONWithLimit[apiWebPushUpdateSubscriptionRequest](r.Body, jsonBodyBytesLimit, false)
	if err != nil || req.Endpoint == "" {
		return errHTTPBadRequestWebPushSubscriptionInvalid
	}
	// Only the browser (auth key) or the owning user may delete; the endpoint URL alone is not a secret.
	// A non-matching request succeeds without deleting anything, so it reveals nothing.
	if err := s.webPush.RemoveSubscription(req.Endpoint, req.Auth, v.MaybeUserID()); err != nil {
		return err
	}
	return s.writeJSON(w, newSuccessResponse())
}

func (s *Server) publishToWebPushEndpoints(v *visitor, m *model.Message) {
	subscriptions, err := s.webPush.SubscriptionsForTopic(m.Topic)
	if err != nil {
		logvm(v, m).Err(err).With(v, m).Warn("Unable to publish web push messages")
		return
	}
	log.Tag(tagWebPush).With(v, m).Debug("Publishing web push message to %d subscribers", len(subscriptions))
	subscriptionID := fmt.Sprintf("%s/%s", s.config.BaseURL, m.Topic)
	payload, err := marshalWebPushMessagePayload(subscriptionID, m.ForJSON(), webPushPayloadSizeLimit)
	if err != nil {
		log.Tag(tagWebPush).Err(err).With(v, m).Warn("Unable to marshal expiring payload")
		return
	}
	// Mozilla endpoints get a shorter payload if needed, so that it fits into the smaller record size
	payloadMozilla := payload
	if len(payload) > webPushMozillaMaxPayload {
		payloadMozilla, err = marshalWebPushMessagePayload(subscriptionID, m.ForJSON(), webPushMozillaMaxPayload)
		if err != nil {
			log.Tag(tagWebPush).Err(err).With(v, m).Warn("Unable to marshal expiring payload")
			return
		}
	}
	authorized := s.webPushAuthorizations(v, m, subscriptions)
	for _, subscription := range subscriptions {
		if authorized != nil && !authorized[subscription.UserID] {
			log.Tag(tagWebPush).With(v, m, subscription).Debug("Not authorized to read topic, skipping web push subscription")
			continue
		}
		subscriptionPayload := payload
		if webPushEndpointMozilla(subscription.Endpoint) {
			subscriptionPayload = payloadMozilla
		}
		if err := s.sendWebPushNotification(subscription, subscriptionPayload, v, m); err != nil {
			log.Tag(tagWebPush).Err(err).With(v, m, subscription).Warn("Unable to publish web push message")
		}
	}
}

// marshalWebPushMessagePayload marshals the web push payload for the message. If the payload exceeds
// the given limit, the body of a copy of the message is cut until it fits. The original message
// is never modified.
func marshalWebPushMessagePayload(subscriptionID string, m *model.Message, limit int) ([]byte, error) {
	clone := *m
	for {
		payload, err := json.Marshal(newWebPushPayload(subscriptionID, &clone))
		if err != nil || len(payload) <= limit || clone.Message == "" {
			return payload, err
		}
		// Escaped characters take more room in the JSON than in the body, so this may take another round
		over := len(payload) - limit
		clone.Message = strings.ToValidUTF8(clone.Message[:max(0, len(clone.Message)-over)], "")
	}
}

// webPushAuthorizations re-checks read access at send time, since access may have been revoked (ACL reset,
// reservation, user deleted) after the subscription was registered. It returns read access by user ID ("" is
// anonymous), looking up all users in one query, or nil if auth is disabled. Denied subscriptions are skipped,
// not deleted, so they recover by themselves if access is granted again.
func (s *Server) webPushAuthorizations(v *visitor, m *model.Message, subscriptions []*wpush.Subscription) map[string]bool {
	if s.userManager == nil {
		return nil
	}

	// Look up all users in one query
	userIDs := make([]string, 0)
	for _, subscription := range subscriptions {
		if subscription.UserID != "" {
			userIDs = append(userIDs, subscription.UserID)
		}
	}
	users, err := s.userManager.UsersByIDs(util.Dedup(userIDs))
	if err != nil {
		log.Tag(tagWebPush).Err(err).With(v, m).Warn("Unable to look up web push subscription users, skipping their subscriptions")
		users = make(map[string]*user.User)
	}

	// Check read access once per user; unknown or deleted users (or a failed lookup) are never treated as anonymous
	authorized := map[string]bool{
		"": s.userManager.Authorize(nil, m.Topic, user.PermissionRead) == nil,
	}
	for userID, u := range users {
		authorized[userID] = !u.Deleted && s.userManager.Authorize(u, m.Topic, user.PermissionRead) == nil
	}
	return authorized
}

func (s *Server) pruneAndNotifyWebPushSubscriptions() {
	if s.config.WebPushPublicKey == "" {
		return
	}
	go func() {
		if err := s.pruneAndNotifyWebPushSubscriptionsInternal(); err != nil {
			log.Tag(tagWebPush).Err(err).Warn("Unable to prune or notify web push subscriptions")
		}
	}()
}

func (s *Server) pruneAndNotifyWebPushSubscriptionsInternal() error {
	// Expire old subscriptions
	if err := s.webPush.RemoveExpiredSubscriptions(s.config.WebPushExpiryDuration); err != nil {
		return err
	}
	// Notify subscriptions that will expire soon
	subscriptions, err := s.webPush.SubscriptionsExpiring(s.config.WebPushExpiryWarningDuration)
	if err != nil {
		return err
	} else if len(subscriptions) == 0 {
		return nil
	}
	payload, err := json.Marshal(newWebPushSubscriptionExpiringPayload())
	if err != nil {
		return err
	}
	warningSent := make([]*wpush.Subscription, 0)
	for _, subscription := range subscriptions {
		if err := s.sendWebPushNotification(subscription, payload); err != nil {
			log.Tag(tagWebPush).Err(err).With(subscription).Warn("Unable to publish expiry imminent warning")
			continue
		}
		warningSent = append(warningSent, subscription)
	}
	if err := s.webPush.MarkExpiryWarningSent(warningSent); err != nil {
		return err
	}
	log.Tag(tagWebPush).Debug("Expired old subscriptions and published %d expiry imminent warnings", len(subscriptions))
	return nil
}

func (s *Server) sendWebPushNotification(sub *wpush.Subscription, message []byte, contexters ...log.Contexter) error {
	log.Tag(tagWebPush).With(sub).With(contexters...).Debug("Sending web push message")
	if !webPushSendAllowed(sub.Endpoint) {
		log.Tag(tagWebPush).With(sub).With(contexters...).Debug("Web push endpoint not allowed, removing endpoint")
		if err := s.webPush.RemoveSubscriptionsByEndpoint(sub.Endpoint); err != nil {
			return err
		}
		return errHTTPBadRequestWebPushEndpointUnknown
	}
	payload := &webpush.Subscription{
		Endpoint: sub.Endpoint,
		Keys: webpush.Keys{
			Auth:   sub.Auth,
			P256dh: sub.P256dh,
		},
	}
	resp, err := webpush.SendNotification(message, payload, &webpush.Options{
		Subscriber:      s.config.WebPushEmailAddress,
		VAPIDPublicKey:  s.config.WebPushPublicKey,
		VAPIDPrivateKey: s.config.WebPushPrivateKey,
		RecordSize:      webPushRecordSize(sub.Endpoint, len(message)),
		Urgency:         webpush.UrgencyHigh, // iOS requires this to ensure delivery
		TTL:             int(s.config.CacheDuration.Seconds()),
		HTTPClient:      webPushHTTPClient,
	})
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		// Timeouts and network errors are temporary (the push service may be slow or down), so
		// keep the subscription; removing it would silently cut off every user of that service
		log.Tag(tagWebPush).With(sub).With(contexters...).Err(err).Debug("Unable to publish web push message, keeping endpoint")
		return err
	} else if errors.Is(err, webpush.ErrMaxPadExceeded) {
		// The payload does not fit into a record, which is a local encoding error, not a gone endpoint
		log.Tag(tagWebPush).With(sub).With(contexters...).Err(err).Debug("Unable to publish web push message, payload too large, keeping endpoint")
		return err
	} else if err != nil {
		log.Tag(tagWebPush).With(sub).With(contexters...).Err(err).Debug("Unable to publish web push message, removing endpoint")
		if err := s.webPush.RemoveSubscriptionsByEndpoint(sub.Endpoint); err != nil {
			return err
		}
		return err
	}
	defer closeWebPushResponse(resp)
	// 413 means the message was too large (Firefox on Android), not that the endpoint is dead
	if resp.StatusCode == 413 {
		log.Tag(tagWebPush).With(sub).With(contexters...).Field("response_code", resp.StatusCode).Debug("Unable to publish web push message, too large, keeping endpoint")
	} else if (resp.StatusCode < 200 || resp.StatusCode > 299) && resp.StatusCode != 429 {
		log.Tag(tagWebPush).With(sub).With(contexters...).Field("response_code", resp.StatusCode).Debug("Unable to publish web push message, unexpected response")
		if err := s.webPush.RemoveSubscriptionsByEndpoint(sub.Endpoint); err != nil {
			return err
		}
		return errHTTPInternalErrorWebPushUnableToPublish.With(sub).With(contexters...)
	}
	return nil
}

// closeWebPushResponse drains (bounded) and closes the response body, so the connection is
// released and can be reused instead of leaking
func closeWebPushResponse(resp *http.Response) {
	_, _ = io.CopyN(io.Discard, resp.Body, webPushResponseDrainLimit)
	_ = resp.Body.Close()
}
