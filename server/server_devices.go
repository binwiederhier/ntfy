package server

import (
	"errors"
	"net/http"
	"regexp"
	"time"

	"heckel.io/ntfy/v2/db"
	"heckel.io/ntfy/v2/device"
	"heckel.io/ntfy/v2/limit"
	"heckel.io/ntfy/v2/log"
	"heckel.io/ntfy/v2/metrics"
	"heckel.io/ntfy/v2/user"
	vis "heckel.io/ntfy/v2/visitor" // Aliased: the server has its own visitor type
)

const (
	tagDevice = "device"

	deviceTopicLimit    = 100
	deviceVersionMaxLen = 32

	// Anyone can mint valid FIDs (the key ships in the apps), so these hold against valid FIDs.
	// The apps debounce re-registrations, and stay on FCM topics and retry when limited.
	deviceCreationLimitBurst     = 6 // New devices per visitor; low, a household has a few devices
	deviceCreationLimitReplenish = time.Hour
	deviceChangeLimitBurst       = 10 // Registrations per existing device, e.g. subscribing to a few topics
	deviceChangeLimitReplenish   = time.Minute
	deviceRegistryLimit          = 5_000_000 // Registered devices in total, against table growth
	deviceLimitKeyPrefix         = "device:"

	// Results of a registration, the "result" label of the device registrations metric
	deviceRegistrationCreated    = "created"
	deviceRegistrationUpdated    = "updated"
	deviceRegistrationFIDChanged = "fid_changed" // An update that also replaced the FID
	deviceRegistrationConflict   = "conflict"    // 409: the row changed since the lookup
)

var (
	deviceIDRegex      = regexp.MustCompile(`^d_[A-Za-z0-9]{24}$`)
	deviceFIDRegex     = regexp.MustCompile(`^[A-Za-z0-9_-]{1,512}$`) // Opaque, base64url today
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
	}
	existingID, existingFID, err := s.devices.Lookup(req.ID, req.FID)
	if err != nil {
		return err
	}
	if err := s.deviceRegistrationAllowed(v, existingID); err != nil {
		return err
	}
	u := v.User()
	topics := make([]string, 0, len(req.Topics))
	rejected := make([]*apiDeviceRejectedTopic, 0)
	seen := make(map[string]bool)
	for _, t := range req.Topics {
		if seen[t.Topic] {
			continue // A topic is stored once per device; duplicates would violate the primary key
		}
		seen[t.Topic] = true
		if s.userManager != nil {
			if err := s.userManager.Authorize(u, t.Topic, user.PermissionRead); err != nil {
				rejected = append(rejected, &apiDeviceRejectedTopic{
					Topic: t.Topic,
					Code:  errHTTPForbidden.Code,
				})
				continue
			}
		}
		topics = append(topics, t.Topic)
	}
	d := &device.Device{
		ID:                req.ID,
		FID:               req.FID,
		Platform:          req.Platform,
		Version:           req.Version,
		UserID:            v.MaybeUserID(),
		LastIP:            vis.Mask(v.IP(), v.env.limitsConfig).String(),
		RequestedDelivery: s.config.FirebaseDefaultDelivery, // Only for a new row
		Delivery:          req.Delivery,
		Topics:            topics,
	}
	if d.Delivery == "" {
		d.Delivery = device.DeliveryTopic // Apps start on FCM topics
	}
	requestedDelivery, err := s.saveDevice(d, existingID, existingFID)
	if err != nil {
		return err
	}
	logvr(v, r).Tag(tagDevice).With(d).Debug("Registered device with %d topic(s), %d rejected", len(topics), len(rejected))
	return s.writeJSON(w, &apiDeviceResponse{
		Success:           true,
		ID:                d.ID,
		RequestedDelivery: requestedDelivery,
		Rejected:          rejected,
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

// saveDevice creates or updates the row the limits were checked for (existingID and its FID, from Lookup), sets
// d.ID and counts the result. If the row changed since the lookup (deleted, or its FID taken by another
// registration), it fails rather than skip the limits; the app's retry looks it up again.
func (s *Server) saveDevice(d *device.Device, existingID, existingFID string) (requestedDelivery string, err error) {
	result := deviceRegistrationCreated
	if existingID == "" {
		d.ID, requestedDelivery, err = s.devices.Create(d)
	} else {
		result = deviceRegistrationUpdated
		if d.FID != existingFID {
			result = deviceRegistrationFIDChanged
		}
		d.ID = existingID
		requestedDelivery, err = s.devices.Update(d)
	}
	if errors.Is(err, device.ErrNotFound) || errors.Is(err, device.ErrExists) {
		metrics.FirebaseDeviceRegistrations.WithLabelValues(d.Platform, deviceRegistrationConflict).Inc()
		return "", errHTTPConflictDeviceChanged
	} else if err != nil {
		return "", err
	}
	metrics.FirebaseDeviceRegistrations.WithLabelValues(d.Platform, result).Inc()
	return requestedDelivery, nil
}

// deviceRegistrationAllowed limits new devices per visitor and in total, and changes per existing
// device (existingID, from Lookup)
func (s *Server) deviceRegistrationAllowed(v *visitor, existingID string) error {
	if existingID == "" {
		if s.devicesCount.Load() >= deviceRegistryLimit {
			return errHTTPInsufficientStorageDevices
		} else if d := s.limiter.Allow(v.key, deviceCreationRule, 1); !d.OK {
			return errHTTPTooManyRequestsLimitDeviceCreation.WithLimitDecision(d)
		}
		return nil
	}
	if d := s.limiter.Allow(deviceLimitKeyPrefix+existingID, deviceChangeRule, 1); !d.OK {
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
	} else if !deviceFIDRegex.MatchString(req.FID) {
		return errHTTPBadRequestDeviceInvalid
	} else if req.Platform != device.PlatformAndroid && req.Platform != device.PlatformIOS {
		return errHTTPBadRequestDeviceInvalid
	} else if len(req.Version) > deviceVersionMaxLen {
		return errHTTPBadRequestDeviceInvalid
	} else if req.Delivery != "" && req.Delivery != device.DeliveryTopic && req.Delivery != device.DeliveryDevice {
		return errHTTPBadRequestDeviceInvalid
	} else if len(req.Topics) > deviceTopicLimit {
		return errHTTPBadRequestDeviceTooManyTopics
	}
	for _, t := range req.Topics {
		if t == nil || !topicRegex.MatchString(t.Topic) {
			return errHTTPBadRequestDeviceInvalid
		}
	}
	return nil
}

// countDevices refreshes the registry size for the limit and the devices gauge, on every node; only the
// manager counts, since a count on every registration would be too expensive
func (s *Server) countDevices() {
	if s.devices == nil {
		return
	}
	counts, err := s.devices.CountByDelivery()
	if err != nil {
		log.Tag(tagManager).Err(err).Warn("Error counting devices")
		return
	}
	total := 0
	metrics.FirebaseDevices.Reset() // Series without devices go away
	for _, c := range counts {
		metrics.FirebaseDevices.WithLabelValues(c.Platform, c.RequestedDelivery, c.Delivery).Set(float64(c.Count))
		total += c.Count
	}
	s.devicesCount.Store(int64(total))
}
