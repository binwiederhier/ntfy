//go:build !nofirebase

package firebase

import (
	"context"
	"errors"
	"hash/fnv"
	"sync"
	"sync/atomic"
	"time"

	"firebase.google.com/go/v4/messaging"
	"heckel.io/ntfy/v2/device"
	"heckel.io/ntfy/v2/log"
	"heckel.io/ntfy/v2/metrics"
	"heckel.io/ntfy/v2/model"
	"heckel.io/ntfy/v2/user"
)

const (
	workerCount  = 64
	queueLimit   = 100_000 // Across all workers
	jobTTL       = 10 * time.Minute
	drainTimeout = 5 * time.Second // Within the server's stopTimeout, before the databases close

	// Every publish looks up its devices in its own goroutine; if the database stalls, they would pile up
	targetsLookupTimeout = 5 * time.Second

	// Topic of the minimal message that probes a FID (see probeFID); never delivered, only validated
	probeTopic       = "probe"
	probeConcurrency = 8 // Probes at a time in ProbeStale
)

// sendJob is one queued send to one device
type sendJob struct {
	target  *device.Target
	message *messaging.Message
	budget  Budget // The publisher's, told about exceeded quotas; nil for none
	queued  time.Time
}

// Service sends messages to the devices registered for their topic: it looks them up, checks
// read access, and queues one send per device on a pool of workers. A device's sends always
// go to the same worker, so they leave this node in order.
type Service struct {
	sender       Sender
	devices      *device.Store
	users        Users // Nil without auth: everyone can read everything
	baseURL      string
	probes       map[string]*messaging.Message // Minimal message by platform, without the FID, see probeFID
	queues       []chan *sendJob
	drainTimeout time.Duration
	stopped      atomic.Bool // Set when the drain timed out: workers send nothing more and leave the database alone
	probing      atomic.Bool // Set while ProbeStale runs
	closed       bool
	wg           sync.WaitGroup
	mu           sync.Mutex // Protects closed, and so the queues against sends after close
}

// NewService creates a service and starts its workers; users is nil without auth
func NewService(sender Sender, devices *device.Store, users Users, baseURL string) *Service {
	s := &Service{
		sender:       sender,
		devices:      devices,
		users:        users,
		baseURL:      baseURL,
		probes:       newProbes(baseURL),
		queues:       make([]chan *sendJob, workerCount),
		drainTimeout: drainTimeout,
	}
	for i := range s.queues {
		s.queues[i] = make(chan *sendJob, queueLimit/workerCount)
		s.wg.Add(1)
		go s.runWorker(s.queues[i])
	}
	return s
}

// Send queues the message for every device registered for its topic that gets it, if the publisher's
// budget has a send for each of them (nil for no limit). It reads from a replica; a device that registered
// a moment ago may miss a message, which its first poll covers.
func (s *Service) Send(m *model.Message, budget Budget) {
	if !isDeviceEvent(m.Event) || s.isClosed() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), targetsLookupTimeout)
	defer cancel()
	targets, err := s.devices.TargetsForTopic(ctx, m.Topic)
	if err != nil {
		log.Tag(tag).With(m).Err(err).Warn("Unable to look up devices for topic")
		return
	} else if len(targets) == 0 {
		return
	}
	eligible := make([]*device.Target, 0, len(targets))
	for _, target := range targets {
		if deviceGets(target.Platform, m.Event) && s.allowed(m, target) {
			eligible = append(eligible, target)
		}
	}
	if len(eligible) == 0 {
		return
	} else if budget != nil && !budget.AllowDeviceSends(len(eligible)) {
		for _, target := range eligible {
			metrics.FirebaseDeviceSends.WithLabelValues(target.Platform, ResultLimited).Inc()
		}
		log.Tag(tag).With(m).Debug("Not sending Firebase message to %d device(s), over the publisher's budget", len(eligible))
		return
	}
	now := time.Now()
	messages := make(map[string]*messaging.Message) // Payload by platform, built once
	queued := 0
	for _, target := range eligible {
		fbm, ok := messages[target.Platform]
		if !ok {
			if fbm, err = toDeviceMessage(m, target.Platform, s.baseURL); err != nil {
				log.Tag(tag).With(m).Err(err).Warn("Unable to build Firebase message")
				return
			}
			messages[target.Platform] = fbm
		}
		job := &sendJob{
			target:  target,
			message: withFID(fbm, target.FID),
			budget:  budget,
			queued:  now,
		}
		if s.enqueue(job) {
			queued++
		} else {
			metrics.FirebaseDeviceSends.WithLabelValues(target.Platform, ResultDropped).Inc()
		}
	}
	log.Tag(tag).With(m).Debug("Queued Firebase message for %d of %d device(s)", queued, len(targets))
}

// Close stops accepting sends and gives the queued ones up to drainTimeout to go out; what
// is left is recovered by the apps' polls. It is idempotent.
func (s *Service) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	for _, queue := range s.queues {
		close(queue)
	}
	s.mu.Unlock()
	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(s.drainTimeout):
		s.stopped.Store(true)
		log.Tag(tag).Warn("Firebase device sends did not drain within %v, dropping the rest", s.drainTimeout)
	}
}

// isClosed returns true once Close was called
func (s *Service) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// allowed returns true if the device's user (or everyone, for anonymous devices) can read the topic,
// checked at send time like web push, so revoked access applies within the ACL cache delay
func (s *Service) allowed(m *model.Message, target *device.Target) bool {
	if s.users == nil {
		return true
	}
	return s.users.Authorize(targetUser(target), m.Topic, user.PermissionRead) == nil
}

// targetUser returns the device's user with the fields read access depends on, read along with the
// target, or nil for anonymous devices; a deleted or unknown user makes the device anonymous, which
// can only reduce what it gets
func targetUser(target *device.Target) *user.User {
	if target.UserName == "" {
		return nil
	}
	return &user.User{
		ID:        target.UserID,
		Name:      target.UserName,
		Role:      user.Role(target.UserRole),
		SyncTopic: target.UserSyncTopic,
	}
}

// enqueue queues the job on its device's worker, or returns false if that queue is full or the service closed
func (s *Service) enqueue(job *sendJob) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	select {
	case s.queues[workerIndex(job.target.DeviceID)] <- job:
		return true
	default:
		return false
	}
}

func (s *Service) runWorker(queue chan *sendJob) {
	defer s.wg.Done()
	for job := range queue {
		if s.stopped.Load() {
			return
		}
		s.process(job)
	}
}

// process sends one job, unless it is too old, counts the result and deletes dead FIDs. A failed send
// is not queued again: the apps' polls recover lost sends.
func (s *Service) process(job *sendJob) {
	platform := job.target.Platform
	if time.Since(job.queued) > jobTTL {
		metrics.FirebaseDeviceSends.WithLabelValues(platform, ResultExpired).Inc()
		return
	}
	result, err := s.sender.Send(job.message)
	metrics.FirebaseDeviceSends.WithLabelValues(platform, result).Inc()
	if err == nil || s.stopped.Load() {
		return
	}
	switch result {
	case ResultUnregistered:
		s.removeDeadFID(job.target)
	case ResultInvalidArgument:
		s.probeFID(job.target, err)
	case ResultQuotaExceeded:
		if job.budget != nil {
			job.budget.QuotaExceeded()
		}
		log.Tag(tag).With(job.target).Err(err).Debug("Unable to send to device, quota exceeded")
	default:
		log.Tag(tag).With(job.target).Err(err).Warn("Unable to send to device (%s)", result)
	}
}

// removeDeadFID removes a device whose FID FCM no longer knows, unless it registered a new FID meanwhile
func (s *Service) removeDeadFID(target *device.Target) {
	if err := s.devices.RemoveWithFID(target.DeviceID, target.FID); err != nil {
		log.Tag(tag).With(target).Err(err).Warn("Unable to remove device with dead FID")
		return
	}
	log.Tag(tag).With(target).Debug("Removed device with dead FID")
}

// ProbeStale probes up to limit devices on device delivery that have not registered since before (see
// device.Store.StaleDeviceDelivery): their app may just not have been opened, so they are not simply expired.
// A device FCM reports as gone is removed, a live one is touched; it returns how many of each. Only one call
// runs at a time, another one returns right away; it stops probing when the service closes.
func (s *Service) ProbeStale(before time.Time, limit int) (removed, kept int) {
	if !s.probing.CompareAndSwap(false, true) {
		return 0, 0
	}
	defer s.probing.Store(false)
	targets, err := s.devices.StaleDeviceDelivery(before, limit)
	if err != nil {
		log.Tag(tag).Err(err).Warn("Unable to look up stale devices")
		return 0, 0
	}
	var wg sync.WaitGroup
	var removedCount, keptCount atomic.Int64
	sem := make(chan struct{}, probeConcurrency)
	for _, target := range targets {
		if s.isClosed() {
			break
		}
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer func() {
				<-sem
				wg.Done()
			}()
			result, err := s.probe(target)
			switch {
			case isDeadFID(result):
				s.removeDeadFID(target)
				removedCount.Add(1)
			case result == ResultOK:
				if err := s.devices.Touch(target.DeviceID, target.FID, time.Now()); err != nil {
					log.Tag(tag).With(target).Err(err).Warn("Unable to touch device")
					return
				}
				keptCount.Add(1)
			default:
				log.Tag(tag).With(target).Err(err).Debug("Unable to probe device (%s), trying again later", result)
			}
		}()
	}
	wg.Wait()
	return int(removedCount.Load()), int(keptCount.Load())
}

// probeFID checks a FID whose send FCM rejected as INVALID_ARGUMENT, which can be the FID's fault or our
// payload's: if a minimal message to it fails validation too, the FID is invalid and the device is removed
func (s *Service) probeFID(target *device.Target, sendErr error) {
	result, err := s.probe(target)
	if isDeadFID(result) {
		log.Tag(tag).With(target).Err(err).Debug("Probe of device failed (%s), removing it", result)
		s.removeDeadFID(target)
		return
	}
	log.Tag(tag).With(target).Err(sendErr).Warn("Unable to send to device (%s), and its probe returned %s", ResultInvalidArgument, result)
}

// probe has FCM validate the platform's minimal message to the device's FID, without delivering it
func (s *Service) probe(target *device.Target) (string, error) {
	probe, ok := s.probes[target.Platform]
	if !ok {
		return ResultOther, errors.New("no probe message for platform")
	}
	return s.sender.Validate(withFID(probe, target.FID))
}

// isDeadFID returns true if a probe's result means the FID is gone or was never valid
func isDeadFID(result string) bool {
	return result == ResultUnregistered || result == ResultInvalidArgument
}

// newProbes builds the minimal message for each platform, the same way as a real one (see probeFID)
func newProbes(baseURL string) map[string]*messaging.Message {
	probes := make(map[string]*messaging.Message)
	for _, platform := range []string{device.PlatformAndroid, device.PlatformIOS} {
		probe, err := toDeviceMessage(model.NewDefaultMessage(probeTopic, probeTopic), platform, baseURL)
		if err != nil {
			log.Tag(tag).Err(err).Warn("Unable to build probe message for %s", platform)
			continue
		}
		probes[platform] = probe
	}
	return probes
}

// workerIndex returns the worker of a device, the same one every time
func workerIndex(deviceID string) int {
	h := fnv.New32a()
	h.Write([]byte(deviceID))
	return int(h.Sum32() % workerCount)
}
