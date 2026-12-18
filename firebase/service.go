//go:build !nofirebase

package firebase

import (
	"hash/fnv"
	"sync"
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
)

// sendJob is one queued send to one device
type sendJob struct {
	target  *device.Target
	message *messaging.Message
	queued  time.Time
}

// Service sends messages to the devices registered for their topic: it looks them up, checks
// read access, and queues one send per device on a pool of workers. A device's sends always
// go to the same worker, so they leave this node in order.
type Service struct {
	sender  Sender
	devices *device.Store
	users   Users // Nil without auth: everyone can read everything
	baseURL string
	queues  []chan *sendJob
	wg      sync.WaitGroup
	closed  bool
	mu      sync.Mutex // Protects closed, and so the queues against sends after close
}

// NewService creates a service and starts its workers; users is nil without auth
func NewService(sender Sender, devices *device.Store, users Users, baseURL string) *Service {
	s := &Service{
		sender:  sender,
		devices: devices,
		users:   users,
		baseURL: baseURL,
		queues:  make([]chan *sendJob, workerCount),
	}
	for i := range s.queues {
		s.queues[i] = make(chan *sendJob, queueLimit/workerCount)
		s.wg.Add(1)
		go s.runWorker(s.queues[i])
	}
	return s
}

// Send queues the message for every device registered for its topic that gets it. It reads from a
// replica; a device that registered a moment ago may miss a message, which its first poll covers.
func (s *Service) Send(m *model.Message) {
	if !isDeviceEvent(m.Event) {
		return
	}
	targets, err := s.devices.TargetsForTopic(m.Topic)
	if err != nil {
		log.Tag(tag).With(m).Err(err).Warn("Unable to look up devices for topic")
		return
	} else if len(targets) == 0 {
		return
	}
	now := time.Now()
	messages := make(map[string]*messaging.Message) // Payload by platform, built once
	queued := 0
	for _, target := range targets {
		if !s.allowed(m, target) {
			continue
		}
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
	case <-time.After(drainTimeout):
		log.Tag(tag).Warn("Firebase device sends did not drain within %v, dropping the rest", drainTimeout)
	}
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
		s.process(job)
	}
}

// process sends one job, unless it is too old, counts the result and deletes dead FIDs. Nothing is
// retried: the apps' polls recover lost sends.
func (s *Service) process(job *sendJob) {
	platform := job.target.Platform
	if time.Since(job.queued) > jobTTL {
		metrics.FirebaseDeviceSends.WithLabelValues(platform, ResultExpired).Inc()
		return
	}
	result, err := s.sender.Send(job.message)
	metrics.FirebaseDeviceSends.WithLabelValues(platform, result).Inc()
	if err == nil {
		return
	}
	switch result {
	case ResultUnregistered, ResultInvalidFID:
		s.removeDeadFID(job.target, result)
	case ResultDeviceQuotaExceeded:
		log.Tag(tag).With(job.target).Err(err).Debug("Device quota exceeded, dropping send")
	default:
		log.Tag(tag).With(job.target).Err(err).Warn("Unable to send to device (%s)", result)
	}
}

// removeDeadFID removes a device whose FID FCM no longer knows, unless it registered a new FID meanwhile
func (s *Service) removeDeadFID(target *device.Target, result string) {
	if err := s.devices.RemoveWithFID(target.DeviceID, target.FID); err != nil {
		log.Tag(tag).With(target).Err(err).Warn("Unable to remove device with dead FID")
		return
	}
	log.Tag(tag).With(target).Debug("Removed device with dead FID (%s)", result)
}

// workerIndex returns the worker of a device, the same one every time
func workerIndex(deviceID string) int {
	h := fnv.New32a()
	h.Write([]byte(deviceID))
	return int(h.Sum32() % workerCount)
}
