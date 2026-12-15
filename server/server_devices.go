package server

import (
	"net/http"
	"regexp"
	"time"

	"heckel.io/ntfy/v2/db"
	"heckel.io/ntfy/v2/device"
	"heckel.io/ntfy/v2/limit"
	"heckel.io/ntfy/v2/log"
	"heckel.io/ntfy/v2/user"
	vis "heckel.io/ntfy/v2/visitor" // Aliased: the server has its own visitor type
)

const (
	tagDevice = "device"

	deviceTopicLimit       = 100
	deviceRefreshInterval  = 24 * time.Hour
	deviceFCMTokenMaxLen   = 4096
	deviceVersionMaxLen    = 32
	deviceMinPriorityFirst = 1
	deviceMinPriorityLast  = 5

	// Anyone can mint valid FCM tokens (the key ships in the apps), so these hold against valid tokens.
	// The apps debounce re-registrations, and stay on FCM topics and retry when limited.
	deviceCreationLimitBurst     = 3 // New devices per visitor; low, a household has a few devices
	deviceCreationLimitReplenish = time.Hour
	deviceChangeLimitBurst       = 5 // Registrations per existing device, e.g. subscribing to a few topics
	deviceChangeLimitReplenish   = time.Minute
	deviceRegistryLimit          = 5_000_000 // Registered devices in total, against table growth
	deviceLimitKeyPrefix         = "device:"
)

var (
	deviceIDRegex      = regexp.MustCompile(`^d_[A-Za-z0-9]{24}$`)
	deviceCreationRule = limit.Rule{
		Kind:   limit.KindDevices,
		Burst:  deviceCreationLimitBurst,
		Refill: deviceCreationLimitReplenish,
	}
	deviceChangeRule = limit.Rule{
		Kind:   limit.KindDeviceChanges,
		Burst:  deviceChangeLimitBurst,
		Refill: deviceChangeLimitReplenish,
	}
)

// handleDeviceRegister creates or updates a device registration with the app's full state. Topics the
// caller can't read are not stored, and are returned as rejected instead of failing the request.
func (s *Server) handleDeviceRegister(w http.ResponseWriter, r *http.Request, v *visitor) error {
	req, err := readJSONWithLimit[apiDeviceRequest](r.Body, jsonBodyBytesLimit*16, false)
	if err != nil {
		return errHTTPBadRequestDeviceInvalid
	} else if err := validateDeviceRequest(req); err != nil {
		return err
	} else if err := s.deviceRegistrationAllowed(v, req); err != nil {
		return err
	}
	u := v.User()
	topics := make([]*device.Topic, 0, len(req.Topics))
	rejected := make([]*apiDeviceRejectedTopic, 0)
	for _, t := range req.Topics {
		if s.userManager != nil {
			if err := s.userManager.Authorize(u, t.Topic, user.PermissionRead); err != nil {
				rejected = append(rejected, &apiDeviceRejectedTopic{
					Topic: t.Topic,
					Code:  errHTTPForbidden.Code,
				})
				continue
			}
		}
		minPriority := t.MinPriority
		if minPriority == 0 {
			minPriority = deviceMinPriorityFirst
		}
		topics = append(topics, &device.Topic{
			Topic:       t.Topic,
			MutedUntil:  t.MutedUntil,
			MinPriority: minPriority,
		})
	}
	d := &device.Device{
		ID:         req.ID,
		FCMToken:   req.FCMToken,
		Platform:   req.Platform,
		Version:    req.Version,
		UserID:     v.MaybeUserID(),
		LastIP:     vis.Mask(v.IP(), v.env.limitsConfig).String(),
		MutedUntil: req.MutedUntil,
		FCMTopics:  !s.config.FirebaseTokenDelivery,
		Topics:     topics,
	}
	id, err := s.devices.Register(d)
	if err != nil {
		return err
	}
	d.ID = id
	logvr(v, r).Tag(tagDevice).With(d).Debug("Registered device with %d topic(s), %d rejected", len(topics), len(rejected))
	return s.writeJSON(w, &apiDeviceResponse{
		Success:         true,
		ID:              id,
		FCMTopics:       d.FCMTopics,
		Rejected:        rejected,
		RefreshInterval: int64(deviceRefreshInterval.Seconds()),
	})
}

// handleDeviceDelete removes a registration. Knowing the ID is the proof of ownership; unknown IDs
// succeed as well, so the response reveals nothing.
func (s *Server) handleDeviceDelete(w http.ResponseWriter, r *http.Request, v *visitor) error {
	matches := apiDevicesSingleRegex.FindStringSubmatch(r.URL.Path)
	if len(matches) != 2 {
		return errHTTPBadRequestDeviceInvalid
	}
	if err := s.devices.Remove(matches[1]); err != nil {
		return err
	}
	return s.writeJSON(w, newSuccessResponse())
}

// deviceRegistrationAllowed limits new devices per visitor and in total, and changes per existing
// device. The check and the registration are not atomic; a race lets one extra through, which is fine.
func (s *Server) deviceRegistrationAllowed(v *visitor, req *apiDeviceRequest) error {
	id, err := s.devices.Lookup(req.ID, req.FCMToken)
	if err != nil {
		return err
	}
	if id == "" {
		if s.devicesCount.Load() >= deviceRegistryLimit {
			return errHTTPInsufficientStorageDevices
		} else if d := s.limiter.Allow(v.key, deviceCreationRule, 1); !d.OK {
			return errHTTPTooManyRequestsLimitDeviceCreation.WithLimitDecision(d)
		}
		return nil
	}
	if d := s.limiter.Allow(deviceLimitKeyPrefix+id, deviceChangeRule, 1); !d.OK {
		return errHTTPTooManyRequestsLimitDeviceChanges.WithLimitDecision(d)
	}
	return nil
}

func (s *Server) ensureDevicesEnabled(next handleFunc) handleFunc {
	return func(w http.ResponseWriter, r *http.Request, v *visitor) error {
		if s.devices == nil {
			return errHTTPNotFound
		}
		return next(w, r, v)
	}
}

// createDeviceStore returns the device registry (user schema, like createTopicStore) if Firebase is configured,
// or nil without a user database: then devices can't register, and apps stay on FCM topics
func createDeviceStore(conf *Config, pool, userDB *db.DB) *device.Store {
	if conf.FirebaseKeyFile == "" {
		return nil
	} else if pool != nil {
		return device.NewPostgresStore(pool)
	} else if userDB != nil {
		return device.NewSQLiteStore(userDB)
	}
	return nil
}

func validateDeviceRequest(req *apiDeviceRequest) error {
	if req.ID != "" && !deviceIDRegex.MatchString(req.ID) {
		return errHTTPBadRequestDeviceInvalid
	} else if req.FCMToken == "" || len(req.FCMToken) > deviceFCMTokenMaxLen {
		return errHTTPBadRequestDeviceInvalid
	} else if req.Platform != device.PlatformAndroid && req.Platform != device.PlatformIOS {
		return errHTTPBadRequestDeviceInvalid
	} else if len(req.Version) > deviceVersionMaxLen || req.MutedUntil < 0 {
		return errHTTPBadRequestDeviceInvalid
	} else if len(req.Topics) > deviceTopicLimit {
		return errHTTPBadRequestDeviceTooManyTopics
	}
	for _, t := range req.Topics {
		if t == nil || !topicRegex.MatchString(t.Topic) || t.MutedUntil < 0 {
			return errHTTPBadRequestDeviceInvalid
		} else if t.MinPriority != 0 && (t.MinPriority < deviceMinPriorityFirst || t.MinPriority > deviceMinPriorityLast) {
			return errHTTPBadRequestDeviceInvalid
		}
	}
	return nil
}

// countDevices refreshes the registry size for the limit, on every node; only the manager counts,
// since a count on every registration would be too expensive
func (s *Server) countDevices() {
	if s.devices == nil {
		return
	}
	count, err := s.devices.Count()
	if err != nil {
		log.Tag(tagManager).Err(err).Warn("Error counting devices")
		return
	}
	s.devicesCount.Store(int64(count))
}
