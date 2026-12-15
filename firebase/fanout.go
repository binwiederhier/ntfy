//go:build !nofirebase

package firebase

import (
	"hash/fnv"
	"math/rand/v2"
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
	fanoutWorkers      = 64
	fanoutQueueLimit   = 100_000 // Across all workers
	fanoutJobTTL       = 10 * time.Minute
	fanoutDrainTimeout = 5 * time.Second // Within the server's stopTimeout, before the databases close
	fanoutPauseMin     = time.Minute
	fanoutPauseMax     = 10 * time.Minute
	fanoutPauseJitter  = 5 // Up to 1/5 of the pause is added, so the nodes don't all resume at once
	fanoutDeviceSkip   = time.Minute
	guardWindow        = time.Minute
	guardMinSends      = 100 // Below this many sends in a window, the guard never trips
	guardPercent       = 5   // Permanent failures above this share of a window's sends stop deletes
)

// sendJob is one queued send to one device
type sendJob struct {
	target  *device.Target
	message *messaging.Message
	queued  time.Time
}

// deleteGuard stops deleting rows when too many sends fail permanently: that is a bug or an
// outage, not a fleet of dead tokens. A row deleted by mistake comes back with the app's next refresh.
type deleteGuard struct {
	windowStart time.Time
	sends       int
	permanent   int
	lastTripped time.Time
}

// Fanout sends messages to the devices registered for their topic: it looks them up, checks
// read access, and queues one send per device on a pool of workers. A device's sends always
// go to the same worker, so they leave this node in order.
type Fanout struct {
	sender      Sender
	devices     *device.Store
	users       Users // Nil without auth: everyone can read everything
	baseURL     string
	queues      []chan *sendJob
	wg          sync.WaitGroup
	closeChan   chan struct{}
	closed      bool
	closeMu     sync.RWMutex // Protects closed and the queues against sends to closed channels
	pause       time.Duration
	pausedUntil time.Time
	skipUntil   map[string]time.Time // Device ID -> end of its 429 skip
	guard       *deleteGuard
	mu          sync.Mutex // Protects pause, pausedUntil, skipUntil and guard
}

// NewFanout creates a fanout and starts its workers; users is nil without auth
func NewFanout(sender Sender, devices *device.Store, users Users, baseURL string) *Fanout {
	f := &Fanout{
		sender:    sender,
		devices:   devices,
		users:     users,
		baseURL:   baseURL,
		queues:    make([]chan *sendJob, fanoutWorkers),
		closeChan: make(chan struct{}),
		skipUntil: make(map[string]time.Time),
		guard:     &deleteGuard{},
	}
	for i := range f.queues {
		f.queues[i] = make(chan *sendJob, fanoutQueueLimit/fanoutWorkers)
		f.wg.Add(1)
		go f.runWorker(f.queues[i])
	}
	return f
}

// Send queues the message for every device registered for its topic that gets it. It reads from a
// replica; a device that registered a moment ago may miss a message, which its first poll covers.
func (f *Fanout) Send(m *model.Message) {
	targets, err := f.devices.TargetsForTopic(m.Topic)
	if err != nil {
		log.Tag(tag).With(m).Err(err).Warn("Unable to look up devices for topic")
		return
	} else if len(targets) == 0 {
		return
	}
	now := time.Now()
	users := make(map[string]*user.User) // Users of this fanout, looked up once each
	queued := 0
	for _, target := range targets {
		if !f.allowed(m, target, users) {
			continue
		}
		fbm, err := toTokenMessage(m, target, f.baseURL)
		if err != nil {
			log.Tag(tag).With(m).Err(err).Warn("Unable to build Firebase message")
			return
		} else if fbm == nil {
			return // Not an event that devices get
		}
		job := &sendJob{
			target:  target,
			message: fbm,
			queued:  now,
		}
		if f.enqueue(job) {
			queued++
		} else {
			metrics.FirebaseTokenSends.WithLabelValues(target.Platform, ResultDropped).Inc()
		}
	}
	log.Tag(tag).With(m).Debug("Queued Firebase message for %d of %d device(s)", queued, len(targets))
}

// Close stops accepting sends and gives the queued ones up to fanoutDrainTimeout to go out; what
// is left is recovered by the apps' polls. It is idempotent.
func (f *Fanout) Close() {
	f.closeMu.Lock()
	if f.closed {
		f.closeMu.Unlock()
		return
	}
	f.closed = true
	close(f.closeChan)
	for _, queue := range f.queues {
		close(queue)
	}
	f.closeMu.Unlock()
	done := make(chan struct{})
	go func() {
		f.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(fanoutDrainTimeout):
		log.Tag(tag).Warn("Firebase token sends did not drain within %v, dropping the rest", fanoutDrainTimeout)
	}
}

// allowed returns true if the device's user (or everyone, for anonymous devices) can read the topic,
// checked at send time like web push, so revoked access applies within the ACL cache delay
func (f *Fanout) allowed(m *model.Message, target *device.Target, users map[string]*user.User) bool {
	if f.users == nil {
		return true
	}
	return f.users.Authorize(f.user(target.UserID, users), m.Topic, user.PermissionRead) == nil
}

// user returns the device's user, or nil for anonymous devices; a user that can't be found (deleted, or a
// database error) makes the device anonymous, which can only reduce what it gets
func (f *Fanout) user(userID string, users map[string]*user.User) *user.User {
	if userID == "" {
		return nil
	} else if u, ok := users[userID]; ok {
		return u
	}
	u, err := f.users.UserByID(userID)
	if err != nil {
		u = nil
	}
	users[userID] = u
	return u
}

// enqueue queues the job on its device's worker, or returns false if that queue is full or the fanout closed
func (f *Fanout) enqueue(job *sendJob) bool {
	f.closeMu.RLock()
	defer f.closeMu.RUnlock()
	if f.closed {
		return false
	}
	select {
	case f.queues[workerIndex(job.target.DeviceID)] <- job:
		return true
	default:
		return false
	}
}

func (f *Fanout) runWorker(queue chan *sendJob) {
	defer f.wg.Done()
	for job := range queue {
		f.process(job)
	}
}

// process sends one job, unless it is too old, its device is waiting out a 429, or everyone is
func (f *Fanout) process(job *sendJob) {
	platform := job.target.Platform
	if time.Since(job.queued) > fanoutJobTTL {
		metrics.FirebaseTokenSends.WithLabelValues(platform, ResultExpired).Inc()
		return
	} else if f.skipped(job.target.DeviceID, time.Now()) {
		metrics.FirebaseTokenSends.WithLabelValues(platform, ResultSkipped).Inc()
		return
	} else if !f.waitUnpaused() {
		metrics.FirebaseTokenSends.WithLabelValues(platform, ResultSkipped).Inc()
		return
	}
	result, err := f.sender.Send(job.message)
	f.handleResult(job, result, err, time.Now())
}

// waitUnpaused waits out a project-wide 429 pause; it returns false if the fanout closed meanwhile
func (f *Fanout) waitUnpaused() bool {
	wait := time.Until(f.pausedUntilTime())
	if wait <= 0 {
		return true
	}
	select {
	case <-time.After(wait):
		return true
	case <-f.closeChan:
		return false
	}
}

// handleResult counts the result and acts on it: deletes dead tokens, and pauses everyone (project 429)
// or only this device (device 429)
func (f *Fanout) handleResult(job *sendJob, result string, err error, now time.Time) {
	metrics.FirebaseTokenSends.WithLabelValues(job.target.Platform, result).Inc()
	permanent := result == ResultUnregistered || result == ResultInvalidToken
	f.mu.Lock()
	f.guard.Record(permanent, now)
	deleteAllowed := f.guard.DeleteAllowed(now)
	switch result {
	case ResultOK:
		f.pause = 0
	case ResultQuotaExceeded:
		f.pause = min(max(2*f.pause, fanoutPauseMin), fanoutPauseMax)
		f.pausedUntil = now.Add(f.pause + rand.N(f.pause/fanoutPauseJitter))
	case ResultDeviceQuotaExceeded:
		f.skipUntil[job.target.DeviceID] = now.Add(fanoutDeviceSkip)
	}
	f.mu.Unlock()
	ev := log.Tag(tag).With(job.target)
	if err != nil {
		ev = ev.Err(err)
	}
	switch {
	case permanent && deleteAllowed:
		if err := f.devices.RemoveWithToken(job.target.DeviceID, job.target.FCMToken); err != nil {
			ev.Err(err).Warn("Unable to remove device with dead token")
		} else {
			ev.Debug("Removed device with dead token (%s)", result)
		}
	case permanent:
		ev.Error("Not removing device with dead token (%s): too many permanent failures, check Firebase", result)
	case result == ResultQuotaExceeded:
		ev.Warn("Firebase quota exceeded, pausing token sends")
	case result != ResultOK && result != ResultDeviceQuotaExceeded:
		ev.Warn("Unable to send to device (%s)", result)
	}
}

// pausedUntilTime returns the end of the current project-wide pause, or the zero time
func (f *Fanout) pausedUntilTime() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.pausedUntil
}

// skipped returns true if the device is waiting out a device-level 429
func (f *Fanout) skipped(deviceID string, now time.Time) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	until, ok := f.skipUntil[deviceID]
	if !ok {
		return false
	} else if !now.Before(until) {
		delete(f.skipUntil, deviceID)
		return false
	}
	return true
}

// workerIndex returns the worker of a device, the same one every time
func workerIndex(deviceID string) int {
	h := fnv.New32a()
	h.Write([]byte(deviceID))
	return int(h.Sum32() % fanoutWorkers)
}

// Record counts a send in the current window
func (g *deleteGuard) Record(permanent bool, now time.Time) {
	g.roll(now)
	g.sends++
	if permanent {
		g.permanent++
	}
}

// DeleteAllowed returns false while the current window has too many permanent failures, and for the
// window after one that had
func (g *deleteGuard) DeleteAllowed(now time.Time) bool {
	g.roll(now)
	if g.sends >= guardMinSends && g.permanent*100 > g.sends*guardPercent {
		g.lastTripped = g.windowStart
	}
	return g.lastTripped.IsZero() || now.Sub(g.lastTripped) >= 2*guardWindow
}

// roll starts a new window once the current one is over
func (g *deleteGuard) roll(now time.Time) {
	if now.Sub(g.windowStart) >= guardWindow {
		g.windowStart = now
		g.sends = 0
		g.permanent = 0
	}
}
