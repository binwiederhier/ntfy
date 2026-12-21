package server

import (
	"errors"
	"net/http"
	"net/netip"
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

	deviceTopicLimit            = 100
	deviceVersionMaxLen         = 32
	deviceRequestBodyBytesLimit = jsonBodyBytesLimit * 16 // The full registration, with up to deviceTopicLimit topics

	// Anyone can mint valid FIDs (the key ships in the apps), so these hold against valid FIDs.
	// The apps debounce re-registrations, and stay on FCM topics and retry when limited.
	deviceCreationLimitBurst  = 6 // New devices per visitor; low, a household has a few devices
	deviceCreationLimitRefill = time.Hour
	deviceChangeLimitBurst    = 10 // Registrations per existing device, e.g. subscribing to a few topics
	deviceChangeLimitRefill   = time.Minute
	deviceLimitKeyPrefix      = "device:"

	// New devices per IPv6 network, on top of the per-visitor limit: a /48 holds 65k visitor keys (/64), so the
	// visitor limit alone would let one network register hundreds of thousands of devices an hour. Mobile
	// carriers put many users in one /48, so this is higher than the visitor limit.
	deviceCreationNetworkPrefixBits  = 48
	deviceCreationNetworkLimitBurst  = 60
	deviceCreationNetworkLimitRefill = time.Minute
	deviceNetworkLimitKeyPrefix      = "device-net:"

	// Device sends a publisher's messages may fan out to, so a topic with many registered devices can't turn
	// each publish into thousands of FCM sends. All or nothing per message, so a message to more devices than
	// the burst never goes to devices; paid tiers are exempt.
	deviceSendLimitBurst  = 1000
	deviceSendLimitRefill = time.Hour / deviceSendLimitBurst // The burst again per hour

	// Devices on FCM topics lose nothing when their row goes (their app registers again when it opens), so
	// the ones that stopped registering are deleted, a batch per manager run
	deviceTopicDeliveryExpiry = 30 * 24 * time.Hour
	devicePruneBatchSize      = 10_000

	// Devices on device delivery can't simply expire: the app only registers when it is opened, and many people
	// never open it. So the leader probes the ones that haven't registered for a while with FCM, a batch per
	// manager run, removes the ones FCM reports gone, and marks the live ones as registered.
	deviceDeliveryProbeAfter = 30 * 24 * time.Hour
	deviceProbeBatchSize     = 200
)

var (
	deviceIDRegex      = regexp.MustCompile(`^` + device.IDPattern + `$`)
	deviceFIDRegex     = regexp.MustCompile(`^[A-Za-z0-9_-]{1,512}$`) // Opaque, base64url today
	deviceCreationRule = limit.Rule{
		Kind:   limit.KindDevices,
		Burst:  deviceCreationLimitBurst,
		Refill: deviceCreationLimitRefill,
	}
	deviceChangeRule = limit.Rule{
		Kind:   limit.KindDeviceChanges,
		Burst:  deviceChangeLimitBurst,
		Refill: deviceChangeLimitRefill,
	}
	deviceCreationNetworkRule = limit.Rule{
		Kind:   limit.KindDevices,
		Burst:  deviceCreationNetworkLimitBurst,
		Refill: deviceCreationNetworkLimitRefill,
	}
	deviceSendRule = limit.Rule{
		Kind:   limit.KindDeviceSends,
		Burst:  deviceSendLimitBurst,
		Refill: deviceSendLimitRefill,
	}
)

// handleDeviceRegister creates or updates a device registration with the app's full state. Topics the
// caller can't read are not stored, and are returned as rejected instead of failing the request.
func (s *Server) handleDeviceRegister(w http.ResponseWriter, r *http.Request, v *visitor) error {
	req, err := readJSONWithLimit[apiDeviceRequest](r.Body, deviceRequestBodyBytesLimit, false)
	if err != nil {
		return errHTTPBadRequestDeviceInvalid
	} else if err := validateDeviceRequest(req); err != nil {
		return err
	}
	existingID, err := s.devices.Lookup(req.ID, req.FID)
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
	requestedDelivery, err := s.saveDevice(d, existingID)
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

// saveDevice creates or updates the row the limits were checked for (existingID, from Lookup), and sets d.ID.
// If the row changed since the lookup (deleted, or its FID taken by another registration), it fails rather
// than skip the limits; the app's retry looks it up again.
func (s *Server) saveDevice(d *device.Device, existingID string) (requestedDelivery string, err error) {
	if existingID == "" {
		d.ID, requestedDelivery, err = s.devices.Create(d)
	} else {
		d.ID = existingID
		requestedDelivery, err = s.devices.Update(d)
	}
	if errors.Is(err, device.ErrNotFound) || errors.Is(err, device.ErrExists) {
		return "", errHTTPConflictDeviceChanged
	} else if err != nil {
		return "", err
	}
	return requestedDelivery, nil
}

// deviceRegistrationAllowed limits new devices per visitor, and changes per existing device (existingID,
// from Lookup). The registry size has no cap; the ntfy_devices_total gauge is there to alert on.
func (s *Server) deviceRegistrationAllowed(v *visitor, existingID string) error {
	if existingID == "" {
		if d := s.limiter.Allow(v.key, deviceCreationRule, 1); !d.OK {
			return errHTTPTooManyRequestsLimitDeviceCreation.WithLimitDecision(d)
		} else if !v.ip.Is6() {
			return nil
		}
		bits := min(deviceCreationNetworkPrefixBits, s.config.VisitorPrefixBitsIPv6)
		key := deviceNetworkLimitKeyPrefix + netip.PrefixFrom(v.ip, bits).Masked().String()
		if d := s.limiter.Allow(key, deviceCreationNetworkRule, 1); !d.OK {
			return errHTTPTooManyRequestsLimitDeviceCreation.WithLimitDecision(d)
		}
		return nil
	}
	if d := s.limiter.Allow(deviceLimitKeyPrefix+existingID, deviceChangeRule, 1); !d.OK {
		return errHTTPTooManyRequestsLimitDeviceChanges.WithLimitDecision(d)
	}
	return nil
}

// countDevices exports the registry size as a gauge. Only the leader counts, since the registry is shared
// and a count over every row is not free.
func (s *Server) countDevices() {
	if s.devices == nil {
		return
	}
	count, err := s.devices.Count()
	if err != nil {
		log.Tag(tagManager).Err(err).Warn("Error counting devices")
		return
	}
	metrics.Devices.Set(float64(count))
}

// pruneDevices deletes the devices on FCM topics that stopped registering (see deviceTopicDeliveryExpiry), and
// starts probing the devices on device delivery that did
func (s *Server) pruneDevices() {
	if s.devices == nil {
		return
	}
	removed, err := s.devices.RemoveExpiredTopicDelivery(time.Now().Add(-deviceTopicDeliveryExpiry), devicePruneBatchSize)
	if err != nil {
		log.Tag(tagManager).Err(err).Warn("Error pruning devices")
	} else {
		log.Tag(tagManager).Debug("Removed %d expired device(s)", removed)
	}
	if s.firebase != nil {
		go s.probeDevices() // Each probe can take up to the send timeout, so the manager doesn't wait for them
	}
}

// probeDevices probes the devices on device delivery that stopped registering (see deviceDeliveryProbeAfter)
func (s *Server) probeDevices() {
	removed, kept := s.firebase.ProbeStale(time.Now().Add(-deviceDeliveryProbeAfter), deviceProbeBatchSize)
	log.Tag(tagManager).Debug("Probed stale devices: removed %d, kept %d", removed, kept)
}

// deviceSendBudget is a publisher's firebase.Budget: the device sends of its visitor key (see deviceSendRule),
// and FCM's quota exceeded pauses its Firebase sends, as on the topic path
type deviceSendBudget struct {
	v *visitor
}

func newDeviceSendBudget(v *visitor) *deviceSendBudget {
	return &deviceSendBudget{
		v: v,
	}
}

// AllowDeviceSends takes n device sends from the visitor's bucket; paid tiers have no limit
func (b *deviceSendBudget) AllowDeviceSends(n int) bool {
	if u := b.v.User(); u != nil && u.Tier != nil {
		return true
	}
	return b.v.env.limiter.Allow(b.v.key, deviceSendRule, int64(n)).OK
}

// QuotaExceeded pauses the visitor's Firebase sends, see visitor.FirebaseTemporarilyDeny
func (b *deviceSendBudget) QuotaExceeded() {
	b.v.FirebaseTemporarilyDeny()
}

// ensureDevicesEnabled returns 404 for the device routes if there is no device registry, i.e. Firebase is off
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
