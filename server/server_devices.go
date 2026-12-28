package server

import (
	"errors"
	"net/http"
	"net/netip"
	"regexp"
	"sort"
	"time"

	"github.com/prometheus/client_golang/prometheus"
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

	// Results of a registration, the "result" label of the device registrations metric
	deviceRegistrationCreated    = "created"
	deviceRegistrationUpdated    = "updated"
	deviceRegistrationFIDChanged = "fid_changed" // An update that also replaced the FID
	deviceRegistrationConflict   = "conflict"    // 409: the row changed since the lookup
	deviceRegistrationInvalid    = "invalid"     // 400: the app sent something it should not have
	deviceRegistrationLimited    = "limited"     // 429: the device creation or change limit
	deviceRegistrationError      = "error"       // 500: the database failed
	devicePlatformUnknown        = "unknown"     // Platform label of a registration without a valid platform

	// Device gauges: a device is stuck in a switch if it is older than this and registered within it, yet not on
	// its requested delivery (the app switches within two registrations). The versions gauge has the most common
	// versions per platform, and the rest as "other", since anyone can register any version.
	deviceActiveWindow      = 24 * time.Hour
	deviceVersionMetricMax  = 20
	deviceVersionMetricRest = "other"

	// Device send limit = daily message limit x this, so a topic with many devices can't turn each publish into
	// thousands of FCM sends (see visitor.deviceSendRule). A message to more devices than the publisher has left
	// goes to none of them.
	deviceSendLimitFactor = 10

	// New devices per IPv6 /48, on top of the per-visitor limit: a /48 holds 256 visitor keys at /56 (ntfy.sh)
	// and 65k at the default /64, and is cheap to get (e.g. from a tunnel broker). People rarely add devices, so
	// many users can share one bucket, unlike the visitor key's other limits.
	deviceCreationNetworkIPv6PrefixBits  = 48
	deviceCreationNetworkIPv6LimitBurst  = 60
	deviceCreationNetworkIPv6LimitRefill = time.Minute
	deviceCreationNetworkIPv6KeyPrefix   = "device-net:"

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
	deviceCreationNetworkIPv6Rule = limit.Rule{
		Kind:   limit.KindDevices,
		Burst:  deviceCreationNetworkIPv6LimitBurst,
		Refill: deviceCreationNetworkIPv6LimitRefill,
	}
)

// handleDeviceRegister creates or updates a device registration with the app's full state. Topics the
// caller can't read are not stored, and are returned as rejected instead of failing the request.
func (s *Server) handleDeviceRegister(w http.ResponseWriter, r *http.Request, v *visitor) error {
	req, err := readJSONWithLimit[apiDeviceRequest](r.Body, deviceRequestBodyBytesLimit, false)
	if err != nil {
		metrics.FirebaseDeviceRegistrations.WithLabelValues(devicePlatformUnknown, deviceRegistrationInvalid).Inc()
		return errHTTPBadRequestDeviceInvalid
	} else if err := validateDeviceRequest(req); err != nil {
		metrics.FirebaseDeviceRegistrations.WithLabelValues(devicePlatformLabel(req.Platform), deviceRegistrationInvalid).Inc()
		return err
	}
	existingID, existingFID, err := s.devices.Lookup(req.ID, req.FID)
	if err != nil {
		metrics.FirebaseDeviceRegistrations.WithLabelValues(req.Platform, deviceRegistrationError).Inc()
		return err
	}
	if err := s.deviceRegistrationAllowed(v, existingID); err != nil {
		metrics.FirebaseDeviceRegistrations.WithLabelValues(req.Platform, deviceRegistrationLimited).Inc()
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
	if req.Received != nil {
		d.Received = &device.Received{
			Topic:  max(req.Received.Topic, 0),
			Device: max(req.Received.Device, 0),
		}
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

// devicePlatformLabel is the platform label for a registration, which for an invalid one may be anything
func devicePlatformLabel(platform string) string {
	if platform == device.PlatformAndroid || platform == device.PlatformIOS {
		return platform
	}
	return devicePlatformUnknown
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
		metrics.FirebaseDeviceRegistrations.WithLabelValues(d.Platform, deviceRegistrationError).Inc()
		return "", err
	}
	metrics.FirebaseDeviceRegistrations.WithLabelValues(d.Platform, result).Inc()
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
		bits := min(deviceCreationNetworkIPv6PrefixBits, s.config.VisitorPrefixBitsIPv6)
		key := deviceCreationNetworkIPv6KeyPrefix + netip.PrefixFrom(v.ip, bits).Masked().String()
		if d := s.limiter.Allow(key, deviceCreationNetworkIPv6Rule, 1); !d.OK {
			return errHTTPTooManyRequestsLimitDeviceCreation.WithLimitDecision(d)
		}
		return nil
	}
	if d := s.limiter.Allow(deviceLimitKeyPrefix+existingID, deviceChangeRule, 1); !d.OK {
		return errHTTPTooManyRequestsLimitDeviceChanges.WithLimitDecision(d)
	}
	return nil
}

// countDevices exports the registry size and the device gauges, from one grouped count. Only the leader counts,
// since the registry is shared and a count over every row is not free.
func (s *Server) countDevices() {
	if s.devices == nil {
		return
	}
	groups, err := s.devices.CountGroups(time.Now().Add(-deviceActiveWindow))
	if err != nil {
		log.Tag(tagManager).Err(err).Warn("Error counting devices")
		return
	}
	total := 0
	byDelivery := make(map[[3]string]int)
	stuck := make(map[[3]string]int)
	received := make(map[[3]string]int)
	versions := make(map[[2]string]int)
	for _, g := range groups {
		total += g.Count
		byDelivery[[3]string{g.Platform, g.RequestedDelivery, g.Delivery}] += g.Count
		if g.Active && !g.New && g.Delivery != g.RequestedDelivery {
			stuck[[3]string{g.Platform, g.RequestedDelivery, g.Delivery}] += g.Count
		}
		if g.Active {
			received[[3]string{g.Platform, g.Delivery, g.Received}] += g.Count // Inactive devices' counts are stale
		}
		versions[[2]string{g.Platform, g.Version}] += g.Count
	}
	metrics.Devices.Set(float64(total))
	setDeviceGauge(metrics.DevicesByDelivery, byDelivery)
	setDeviceGauge(metrics.DevicesDeliveryMismatch, stuck)
	setDeviceGauge(metrics.DevicesReceived, received)
	metrics.DevicesByVersion.Reset()
	for key, count := range topDeviceVersions(versions) {
		metrics.DevicesByVersion.WithLabelValues(key[0], key[1]).Set(float64(count))
	}
}

// clearDeviceGauges removes the device counts of a node that is not the leader (anymore), so that max() over
// the nodes is the leader's count, not a stale one
func clearDeviceGauges() {
	metrics.Devices.Set(0)
	metrics.DevicesByDelivery.Reset()
	metrics.DevicesDeliveryMismatch.Reset()
	metrics.DevicesReceived.Reset()
	metrics.DevicesByVersion.Reset()
}

// setDeviceGauge replaces all series of the gauge, so series without devices go away
func setDeviceGauge(gauge *prometheus.GaugeVec, counts map[[3]string]int) {
	gauge.Reset()
	for labels, count := range counts {
		gauge.WithLabelValues(labels[0], labels[1], labels[2]).Set(float64(count))
	}
}

// topDeviceVersions keeps the deviceVersionMetricMax most common versions per platform, and adds up the rest
// as deviceVersionMetricRest, so that made-up versions can't blow up the number of series
func topDeviceVersions(versions map[[2]string]int) map[[2]string]int {
	byPlatform := make(map[string][][2]string)
	for key := range versions {
		byPlatform[key[0]] = append(byPlatform[key[0]], key)
	}
	top := make(map[[2]string]int)
	for platform, keys := range byPlatform {
		sort.Slice(keys, func(i, j int) bool {
			return versions[keys[i]] > versions[keys[j]] || (versions[keys[i]] == versions[keys[j]] && keys[i][1] < keys[j][1])
		})
		for i, key := range keys {
			if i < deviceVersionMetricMax {
				top[key] = versions[key]
			} else {
				top[[2]string{platform, deviceVersionMetricRest}] += versions[key]
			}
		}
	}
	return top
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
		// Each probe can take up to the send timeout, so the manager doesn't wait for them
		go s.firebase.ProbeStale(time.Now().Add(-deviceDeliveryProbeAfter), deviceProbeBatchSize)
	}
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

// devicePublisher is the visitor that published a message, as the firebase.Publisher of its device sends
type devicePublisher struct {
	v *visitor
}

func newDevicePublisher(v *visitor) *devicePublisher {
	return &devicePublisher{
		v: v,
	}
}

// AllowDeviceSends takes n sends from the visitor's device send budget, see visitor.DeviceSendsAllowed
func (p *devicePublisher) AllowDeviceSends(n int) bool {
	return p.v.DeviceSendsAllowed(n)
}

// QuotaExceeded pauses the visitor's Firebase sends, see visitor.FirebaseTemporarilyDeny
func (p *devicePublisher) QuotaExceeded() {
	p.v.FirebaseTemporarilyDeny()
}
