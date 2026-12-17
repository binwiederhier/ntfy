//go:build !nofirebase

package firebase

import (
	"errors"
	"path/filepath"
	"sort"
	"sync"
	"testing"
	"time"

	"firebase.google.com/go/v4/messaging"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
	"heckel.io/ntfy/v2/device"
	"heckel.io/ntfy/v2/metrics"
	"heckel.io/ntfy/v2/model"
	"heckel.io/ntfy/v2/user"
	"heckel.io/ntfy/v2/util"
)

// testSender records the messages it is given, and answers with the result configured for
// the message's FID (ResultOK by default)
type testSender struct {
	results  map[string]string
	block    chan struct{} // If set, every send waits for it to be closed
	messages []*messaging.Message
	mu       sync.Mutex
}

func newTestSender() *testSender {
	return &testSender{
		results:  make(map[string]string),
		messages: make([]*messaging.Message, 0),
	}
}

func (s *testSender) Send(m *messaging.Message) (string, error) {
	if s.block != nil {
		<-s.block
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.messages = append(s.messages, m)
	if result, ok := s.results[m.Fid]; ok {
		return result, errors.New(result)
	}
	return ResultOK, nil
}

func (s *testSender) SetResult(fid, result string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.results[fid] = result
}

func (s *testSender) FIDs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	fids := make([]string, 0, len(s.messages))
	for _, m := range s.messages {
		fids = append(fids, m.Fid)
	}
	sort.Strings(fids)
	return fids
}

func (s *testSender) Messages() []*messaging.Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append(make([]*messaging.Message, 0), s.messages...)
}

func TestFanout_DeadFIDs(t *testing.T) {
	sender := newTestSender()
	store := newTestStore(t)
	f := NewFanout(sender, store, nil, testBaseURL)
	t.Cleanup(f.Close)
	unavailableBefore := testutil.ToFloat64(metrics.FirebaseDeviceSends.WithLabelValues(device.PlatformIOS, ResultUnavailable))
	registerTestDevice(t, store, "unregistered", device.PlatformAndroid, "mytopic")
	registerTestDevice(t, store, "invalid-fid", device.PlatformAndroid, "mytopic")
	registerTestDevice(t, store, "invalid-argument", device.PlatformAndroid, "mytopic")
	registerTestDevice(t, store, "unavailable", device.PlatformIOS, "mytopic")
	sender.SetResult("unregistered", ResultUnregistered)
	sender.SetResult("invalid-fid", ResultInvalidFID)
	sender.SetResult("invalid-argument", ResultInvalidArgument) // Our bug, not the FID's
	sender.SetResult("unavailable", ResultUnavailable)

	f.Send(model.NewDefaultMessage("mytopic", "hi"))
	waitFor(t, func() bool {
		count, err := store.Count()
		return err == nil && count == 2
	})
	targets, err := store.TargetsForTopic("mytopic")
	require.Nil(t, err)
	fids := make([]string, 0)
	for _, target := range targets {
		fids = append(fids, target.FID)
	}
	sort.Strings(fids)
	require.Equal(t, []string{"invalid-argument", "unavailable"}, fids)
	require.Equal(t, unavailableBefore+1, testutil.ToFloat64(metrics.FirebaseDeviceSends.WithLabelValues(device.PlatformIOS, ResultUnavailable)))
}

func TestFanout_FleetGuard(t *testing.T) {
	guard := &deleteGuard{}
	now := time.Now()
	for i := 0; i < guardMinSends; i++ {
		guard.Record(false, now)
	}
	require.True(t, guard.DeleteAllowed(now))
	for i := 0; i < guardMinSends; i++ {
		guard.Record(true, now) // Half of the sends fail permanently: a bug or an outage, not dead FIDs
	}
	require.False(t, guard.DeleteAllowed(now))
	require.False(t, guard.DeleteAllowed(now.Add(guardWindow))) // The next window remembers it
	require.True(t, guard.DeleteAllowed(now.Add(2*guardWindow)))

	// Few sends: a single dead FID is not a fleet problem
	guard = &deleteGuard{}
	guard.Record(true, now)
	require.True(t, guard.DeleteAllowed(now))
}

func TestFanout_ProjectQuotaPauses(t *testing.T) {
	f := newTestFanout(t, newTestSender())
	now := time.Now()
	f.handleResult(newTestJob("t1", now), ResultQuotaExceeded, nil, now)
	require.Equal(t, now.Add(fanoutPause), f.pausedUntilTime())

	later := now.Add(time.Second)
	f.handleResult(newTestJob("t1", now), ResultQuotaExceeded, nil, later)
	require.Equal(t, later.Add(fanoutPause), f.pausedUntilTime()) // Fixed, not doubled
}

func TestFanout_DeviceQuotaDoesNotPause(t *testing.T) {
	f := newTestFanout(t, newTestSender())
	now := time.Now()
	f.handleResult(newTestJob("t1", now), ResultDeviceQuotaExceeded, nil, now)
	require.True(t, f.pausedUntilTime().IsZero()) // Other devices are not affected
}

func TestFanout_ExpiresAfterPause(t *testing.T) {
	sender := newTestSender()
	f := newTestFanout(t, sender)
	f.mu.Lock()
	f.pausedUntil = time.Now().Add(300 * time.Millisecond)
	f.mu.Unlock()
	f.enqueue(newTestJob("stale", time.Now().Add(-fanoutJobTTL+100*time.Millisecond))) // Expires during the pause
	f.enqueue(newTestJob("fresh", time.Now()))
	waitFor(t, func() bool {
		return len(sender.FIDs()) >= 1
	})
	time.Sleep(100 * time.Millisecond)
	require.Equal(t, []string{"fresh"}, sender.FIDs())
}

func TestFanout_BuildsPayloadOncePerPlatform(t *testing.T) {
	sender := newTestSender()
	store := newTestStore(t)
	f := NewFanout(sender, store, nil, testBaseURL)
	t.Cleanup(f.Close)
	registerTestDevice(t, store, "ios1", device.PlatformIOS, "mytopic")
	registerTestDevice(t, store, "ios2", device.PlatformIOS, "mytopic")
	registerTestDevice(t, store, "android1", device.PlatformAndroid, "mytopic")

	f.Send(model.NewDefaultMessage("mytopic", "hi"))
	waitFor(t, func() bool {
		return len(sender.FIDs()) == 3
	})
	require.Equal(t, []string{"android1", "ios1", "ios2"}, sender.FIDs())
	var ios []*messaging.Message
	for _, m := range sender.Messages() {
		if m.APNS != nil {
			ios = append(ios, m)
		}
	}
	require.Len(t, ios, 2)
	require.Same(t, ios[0].APNS, ios[1].APNS) // Built once, sent with each device's FID
}

func TestFanout_ExpiredJobDropped(t *testing.T) {
	sender := newTestSender()
	f := newTestFanout(t, sender)
	f.enqueue(newTestJob("old", time.Now().Add(-fanoutJobTTL-time.Second)))
	f.enqueue(newTestJob("new", time.Now()))
	waitFor(t, func() bool {
		return len(sender.FIDs()) == 1
	})
	time.Sleep(100 * time.Millisecond)
	require.Equal(t, []string{"new"}, sender.FIDs())
}

func TestFanout_QueueFullDrops(t *testing.T) {
	sender := newTestSender()
	sender.block = make(chan struct{})
	f := newTestFanout(t, sender)
	queued := 0
	for i := 0; i < fanoutQueueLimit/fanoutWorkers+2; i++ {
		if f.enqueue(newTestJob("same-device", time.Now())) {
			queued++
		}
	}
	// One job is with the worker, the rest fill its queue; the same device always goes to the same worker
	require.Equal(t, fanoutQueueLimit/fanoutWorkers+1, queued)
	close(sender.block)
}

func TestFanout_CloseDrainsQueue(t *testing.T) {
	sender := newTestSender()
	f := newTestFanout(t, sender)
	for _, fid := range []string{"a", "b", "c"} {
		f.enqueue(newTestJob(fid, time.Now()))
	}
	f.Close()
	require.Equal(t, []string{"a", "b", "c"}, sender.FIDs())
	require.False(t, f.enqueue(newTestJob("d", time.Now()))) // Closed
	f.Close()                                                // Idempotent
}

func TestFanout_WorkerIndexStable(t *testing.T) {
	require.Equal(t, workerIndex("d_abc"), workerIndex("d_abc"))
	seen := make(map[int]bool)
	for i := 0; i < 1000; i++ {
		index := workerIndex(util.RandomStringPrefix("d_", 26))
		require.True(t, index >= 0 && index < fanoutWorkers)
		seen[index] = true
	}
	require.Greater(t, len(seen), fanoutWorkers/2)
}

// newTestServerWithFanout returns a server with a device registry and device delivery, sending to a fake
func newTestFanout(t *testing.T, sender *testSender) *Fanout {
	f := NewFanout(sender, nil, nil, testBaseURL)
	t.Cleanup(f.Close)
	return f
}

func newTestJob(fid string, queued time.Time) *sendJob {
	return &sendJob{
		target: &device.Target{
			DeviceID: "d_" + fid,
			FID:      fid,
			Platform: device.PlatformAndroid,
		},
		message: &messaging.Message{
			Fid: fid,
		},
		queued: queued,
	}
}

// newTestStore returns a device registry on a fresh SQLite user database
func newTestStore(t *testing.T) *device.Store {
	d, err := user.OpenSQLite(filepath.Join(t.TempDir(), "user.db"))
	require.Nil(t, err)
	t.Cleanup(func() {
		d.Close()
	})
	_, err = user.NewSQLiteManager(d, "", &user.Config{})
	require.Nil(t, err)
	return device.NewSQLiteStore(d)
}

func registerTestDevice(t *testing.T, store *device.Store, fid, platform string, topics ...string) {
	_, _, err := store.Create(&device.Device{
		FID:               fid,
		Platform:          platform,
		RequestedDelivery: device.DeliveryDevice,
		Delivery:          device.DeliveryDevice,
		Topics:            topics,
	})
	require.Nil(t, err)
}

func waitFor(t *testing.T, f func() bool) {
	start := time.Now()
	for time.Since(start) < 5*time.Second {
		if f() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("Function f did not succeed in time")
}
