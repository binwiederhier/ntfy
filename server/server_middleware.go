package server

import (
	"errors"
	"fmt"
	"math"
	"net/http"

	"heckel.io/ntfy/v2/limit"
	"heckel.io/ntfy/v2/user"
	"heckel.io/ntfy/v2/util"
)

type contextKey int

const (
	contextRateVisitor contextKey = iota + 2586
	contextTopic
	contextMatrixPushKey
	contextVisitorIP   // Client IP extracted in maybeAuthenticate; reused by the abuse ban-feed (see ban.Service.Record)
	contextAdminSocket // Set (to true) on requests that arrived over the admin socket, see isAdminSocketRequest
)

// Rate limit headers of draft-ietf-httpapi-ratelimit-headers-11, sent on publishes
const (
	headerRateLimitPolicy = "RateLimit-Policy"
	headerRateLimit       = "RateLimit"
)

func (s *Server) limitRequests(next handleFunc) handleFunc {
	return func(w http.ResponseWriter, r *http.Request, v *visitor) error {
		if util.ContainsIP(s.config.VisitorRequestExemptPrefixes, v.ip) {
			return next(w, r, v)
		} else if d := v.RequestAllowed(); !d.OK {
			return errHTTPTooManyRequestsLimitRequests.WithLimitDecision(d)
		}
		return next(w, r, v)
	}
}

// limitRequestsWithTopic limits requests with a topic and stores the rate-limiting-subscriber and topic into request.Context
func (s *Server) limitRequestsWithTopic(next handleFunc) handleFunc {
	return func(w http.ResponseWriter, r *http.Request, v *visitor) error {
		t, err := s.topicFromPath(v, r.URL.Path)
		if err != nil {
			return err
		}
		vrate := v
		rateVisitor, err := s.rateVisitor(t) // Once per request, so the publish handler sees the same rate visitor
		if err != nil {
			return err
		} else if rateVisitor != nil {
			vrate = rateVisitor
		}
		r = withContext(r, map[contextKey]any{
			contextRateVisitor: vrate,
			contextTopic:       t,
		})
		if util.ContainsIP(s.config.VisitorRequestExemptPrefixes, v.ip) {
			return next(w, r, v)
		}
		d := vrate.RequestAllowed()
		if !d.OK {
			return errHTTPTooManyRequestsLimitRequests.WithLimitDecision(d)
		}
		setRateLimitHeaders(w, d)
		return next(w, r, v)
	}
}

// setRateLimitHeaders adds the decision's limit as a policy named after its kind, e.g.
// RateLimit-Policy: "messages";q=250;w=86400 and RateLimit: "messages";r=249;t=3600. Each policy
// is its own field line, which the draft allows; a decision without a quota adds nothing.
func setRateLimitHeaders(w http.ResponseWriter, d limit.Decision) {
	if d.Quota <= 0 {
		return
	}
	policy := fmt.Sprintf(`"%s";q=%d`, d.Kind, d.Quota)
	if d.Window > 0 {
		policy += fmt.Sprintf(";w=%d", int64(math.Ceil(d.Window.Seconds())))
	}
	current := fmt.Sprintf(`"%s";r=%d`, d.Kind, d.Remaining)
	if d.Reset > 0 {
		current += fmt.Sprintf(";t=%d", int64(math.Ceil(d.Reset.Seconds()))) // Rounded up like Retry-After, so the two agree
	}
	w.Header().Add(headerRateLimitPolicy, policy)
	w.Header().Add(headerRateLimit, current)
}

func (s *Server) ensureWebEnabled(next handleFunc) handleFunc {
	return func(w http.ResponseWriter, r *http.Request, v *visitor) error {
		if s.config.WebRoot == "" {
			return errHTTPNotFound
		}
		return next(w, r, v)
	}
}

func (s *Server) ensureWebPushEnabled(next handleFunc) handleFunc {
	return func(w http.ResponseWriter, r *http.Request, v *visitor) error {
		if s.config.WebRoot == "" || s.config.WebPushPublicKey == "" {
			return errHTTPNotFound
		}
		return next(w, r, v)
	}
}

func (s *Server) ensureUserManager(next handleFunc) handleFunc {
	return func(w http.ResponseWriter, r *http.Request, v *visitor) error {
		if s.userManager == nil {
			return errHTTPNotFound
		}
		return next(w, r, v)
	}
}

func (s *Server) ensureUser(next handleFunc) handleFunc {
	return s.ensureUserManager(func(w http.ResponseWriter, r *http.Request, v *visitor) error {
		if v.User() == nil {
			return errHTTPUnauthorized
		}
		return next(w, r, v)
	})
}

func (s *Server) ensureAdmin(next handleFunc) handleFunc {
	return s.ensureUserManager(func(w http.ResponseWriter, r *http.Request, v *visitor) error {
		if !v.User().IsAdmin() {
			return errHTTPUnauthorized
		}
		return next(w, r, v)
	})
}

// ensureTermsAccepted rejects users who did not accept the terms of service by the deadline. It is for the
// account endpoints that change a user's topics; for requests to a topic, userManager.Authorize checks this.
// Without it, they could open a reserved topic to everyone, and then use it anonymously.
func (s *Server) ensureTermsAccepted(next handleFunc) handleFunc {
	return s.ensureUserManager(func(w http.ResponseWriter, r *http.Request, v *visitor) error {
		if s.userManager.TermsOverdue(v.User()) {
			return s.termsNotAcceptedError()
		}
		return next(w, r, v)
	})
}

func (s *Server) ensureCallsEnabled(next handleFunc) handleFunc {
	return func(w http.ResponseWriter, r *http.Request, v *visitor) error {
		if s.config.TwilioAccount == "" || s.userManager == nil {
			return errHTTPNotFound
		}
		return next(w, r, v)
	}
}

func (s *Server) ensureEmailsEnabled(next handleFunc) handleFunc {
	return func(w http.ResponseWriter, r *http.Request, v *visitor) error {
		if s.mailer == nil || s.userManager == nil {
			return errHTTPNotFound
		}
		return next(w, r, v)
	}
}

func (s *Server) ensurePaymentsEnabled(next handleFunc) handleFunc {
	return func(w http.ResponseWriter, r *http.Request, v *visitor) error {
		if s.config.StripeSecretKey == "" || s.stripe == nil {
			return errHTTPNotFound
		}
		return next(w, r, v)
	}
}

func (s *Server) ensureStripeCustomer(next handleFunc) handleFunc {
	return s.ensureUser(func(w http.ResponseWriter, r *http.Request, v *visitor) error {
		if v.User().Billing.StripeCustomerID == "" {
			return errHTTPBadRequestNotAPaidUser
		}
		return next(w, r, v)
	})
}

func (s *Server) withAccountSync(next handleFunc) handleFunc {
	return func(w http.ResponseWriter, r *http.Request, v *visitor) error {
		err := next(w, r, v)
		if err == nil {
			s.publishSyncEventAsync(v)
		}
		return err
	}
}

func (s *Server) authorizeTopicWrite(next handleFunc) handleFunc {
	return s.authorizeTopic(next, user.PermissionWrite)
}

func (s *Server) authorizeTopicRead(next handleFunc) handleFunc {
	return s.authorizeTopic(next, user.PermissionRead)
}

func (s *Server) authorizeTopic(next handleFunc, perm user.Permission) handleFunc {
	return func(w http.ResponseWriter, r *http.Request, v *visitor) error {
		if s.userManager == nil {
			return next(w, r, v)
		}
		topics, _, err := s.topicsFromPath(v, r.URL.Path)
		if err != nil {
			return err
		}
		u := v.User()
		for _, t := range topics {
			if err := s.userManager.Authorize(u, t.ID, perm); errors.Is(err, user.ErrUnauthorized) || errors.Is(err, user.ErrTermsNotAccepted) {
				logvr(v, r).With(t).Err(err).Debug("Access to topic %s not authorized", t.ID)
				return s.forbiddenError(err).With(t)
			} else if err != nil {
				return err // The access could not be checked, e.g. because the database is locked or down
			}
		}
		return next(w, r, v)
	}
}

// forbiddenError returns the HTTP error for an error of userManager.Authorize
func (s *Server) forbiddenError(err error) *errHTTP {
	if errors.Is(err, user.ErrTermsNotAccepted) {
		return s.termsNotAcceptedError()
	}
	return errHTTPForbidden
}

// termsNotAcceptedError returns errHTTPForbiddenTermsNotAccepted with a link to the server's terms of service
func (s *Server) termsNotAcceptedError() *errHTTP {
	return errHTTPForbiddenTermsNotAccepted.WithLink(s.config.TermsURL)
}
