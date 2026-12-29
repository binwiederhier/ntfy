//go:build !nofirebase

package firebase

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"sync"
	"testing"
	"time"

	"firebase.google.com/go/v4/messaging"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
	"heckel.io/ntfy/v2/db"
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
	probes   map[string]string // Results of Validate by FID (ResultOK by default)
	probed   []string
	validate chan struct{} // If set, every Validate waits for it to be closed
	block    chan struct{} // If set, every send waits for it to be closed
	messages []*messaging.Message
	mu       sync.Mutex
}

func newTestSender() *testSender {
	return &testSender{
		results:  make(map[string]string),
		probes:   make(map[string]string),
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

func (s *testSender) Validate(m *messaging.Message) (string, error) {
	s.mu.Lock()
	s.probed = append(s.probed, m.Fid)
	block := s.validate
	s.mu.Unlock()
	if block != nil {
		<-block
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if result, ok := s.probes[m.Fid]; ok {
		return result, errors.New(result)
	}
	return ResultOK, nil
}

func (s *testSender) SetProbeResult(fid, result string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.probes[fid] = result
}

func (s *testSender) Probed() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	probed := append(make([]string, 0), s.probed...)
	sort.Strings(probed)
	return probed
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

// testUsers lets everyone read every topic but the denied one
type testUsers struct {
	denied string
}

func (u *testUsers) Authorize(_ *user.User, topic string, _ user.Permission) error {
	if topic == u.denied {
		return user.ErrUnauthorized
	}
	return nil
}

func (s *testSender) Messages() []*messaging.Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append(make([]*messaging.Message, 0), s.messages...)
}

func TestService_DeadFIDs(t *testing.T) {
	sender := newTestSender()
	store := newTestStore(t)
	s := NewService(sender, store, nil, testBaseURL)
	t.Cleanup(s.Close)
	unavailableBefore := testutil.ToFloat64(metrics.FirebaseDeviceSends.WithLabelValues(device.PlatformIOS, ResultUnavailable))
	registerTestDevice(t, store, "unregistered", device.PlatformAndroid, "mytopic")
	registerTestDevice(t, store, "invalid-argument", device.PlatformAndroid, "mytopic")
	registerTestDevice(t, store, "unavailable", device.PlatformIOS, "mytopic")
	sender.SetResult("unregistered", ResultUnregistered)
	sender.SetResult("invalid-argument", ResultInvalidArgument) // Not proof the app is gone
	sender.SetResult("unavailable", ResultUnavailable)

	s.Send(model.NewDefaultMessage("mytopic", "hi"), newTestPublisher())
	waitFor(t, func() bool {
		count, err := store.Count()
		return err == nil && count == 2
	})
	targets, err := store.TargetsForTopic(context.Background(), "mytopic")
	require.Nil(t, err)
	fids := make([]string, 0)
	for _, target := range targets {
		fids = append(fids, target.FID)
	}
	sort.Strings(fids)
	require.Equal(t, []string{"invalid-argument", "unavailable"}, fids)
	require.Equal(t, unavailableBefore+1, testutil.ToFloat64(metrics.FirebaseDeviceSends.WithLabelValues(device.PlatformIOS, ResultUnavailable)))
}

func TestService_DeletesAndClearsSkipIOS(t *testing.T) {
	sender := newTestSender()
	store := newTestStore(t)
	s := NewService(sender, store, nil, testBaseURL)
	t.Cleanup(s.Close)
	registerTestDevice(t, store, "ios1", device.PlatformIOS, "mytopic")
	registerTestDevice(t, store, "android1", device.PlatformAndroid, "mytopic")

	// The iOS app ignores deletes and clears, so only Android gets them
	s.Send(model.NewActionMessage(model.MessageDeleteEvent, "mytopic", "seq1"), newTestPublisher())
	s.Send(model.NewActionMessage(model.MessageClearEvent, "mytopic", "seq1"), newTestPublisher())
	waitFor(t, func() bool {
		return len(sender.FIDs()) >= 2
	})
	time.Sleep(100 * time.Millisecond)
	require.Equal(t, []string{"android1", "android1"}, sender.FIDs())
}

func TestService_BuildsPayloadOncePerPlatform(t *testing.T) {
	sender := newTestSender()
	store := newTestStore(t)
	s := NewService(sender, store, nil, testBaseURL)
	t.Cleanup(s.Close)
	registerTestDevice(t, store, "ios1", device.PlatformIOS, "mytopic")
	registerTestDevice(t, store, "ios2", device.PlatformIOS, "mytopic")
	registerTestDevice(t, store, "android1", device.PlatformAndroid, "mytopic")

	s.Send(model.NewDefaultMessage("mytopic", "hi"), newTestPublisher())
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

func TestService_ExpiredJobDropped(t *testing.T) {
	sender := newTestSender()
	s := newTestService(t, sender)
	s.enqueue(newTestJob("old", time.Now().Add(-jobTTL-time.Second)))
	s.enqueue(newTestJob("new", time.Now()))
	waitFor(t, func() bool {
		return len(sender.FIDs()) == 1
	})
	time.Sleep(100 * time.Millisecond)
	require.Equal(t, []string{"new"}, sender.FIDs())
}

func TestService_QueueFullDrops(t *testing.T) {
	sender := newTestSender()
	sender.block = make(chan struct{})
	s := newTestService(t, sender)
	t.Cleanup(func() {
		close(sender.block)
	})
	depth := testutil.ToFloat64(metrics.FirebaseDeviceQueueDepth)
	require.True(t, s.enqueue(newTestJob("same-device", time.Now())))
	waitFor(t, func() bool {
		return testutil.ToFloat64(metrics.FirebaseDeviceQueueDepth) == depth // The worker took it, and is blocked
	})
	queued := 0
	for i := 0; i < queueLimit/workerCount+1; i++ {
		if s.enqueue(newTestJob("same-device", time.Now())) {
			queued++
		}
	}
	// One job is with the worker, the rest fill its queue; the same device always goes to the same worker
	require.Equal(t, queueLimit/workerCount, queued)
	require.Equal(t, depth+float64(queued), testutil.ToFloat64(metrics.FirebaseDeviceQueueDepth)) // The dropped one is not counted
}

func TestService_CloseDrainsQueue(t *testing.T) {
	sender := newTestSender()
	s := newTestService(t, sender)
	for _, fid := range []string{"a", "b", "c"} {
		s.enqueue(newTestJob(fid, time.Now()))
	}
	s.Close()
	require.Equal(t, []string{"a", "b", "c"}, sender.FIDs())
	require.False(t, s.enqueue(newTestJob("d", time.Now()))) // Closed
	s.Close()                                                // Idempotent
}

func TestService_CloseStopsWorkersAfterDrainTimeout(t *testing.T) {
	sender := newTestSender()
	sender.block = make(chan struct{})
	s := newTestService(t, sender)
	s.drainTimeout = 100 * time.Millisecond
	for i := 0; i < 5; i++ {
		s.enqueue(newTestJob("same-device", time.Now())) // One worker: the first send blocks, four wait
	}
	s.Close() // Times out
	close(sender.block)
	s.wg.Wait()
	require.Len(t, sender.FIDs(), 1) // Only the send that was under way; the queued ones are not sent anymore
}

func TestService_MetricsSend(t *testing.T) {
	sender := newTestSender()
	store := newTestStore(t)
	s := NewService(sender, store, nil, testBaseURL)
	t.Cleanup(s.Close)
	registerTestDevice(t, store, "ios1", device.PlatformIOS, "mytopic")
	registerTestDevice(t, store, "android1", device.PlatformAndroid, "mytopic")
	registerTestDevice(t, store, "android2", device.PlatformAndroid, "mytopic")
	lookups, _ := histogramStats(t, metrics.FirebaseDeviceLookupDurationSeconds)
	messages, devices := histogramStats(t, metrics.FirebaseDevicesPerMessage)
	waits, _ := histogramStats(t, metrics.FirebaseDeviceQueueWaitSeconds)
	sends, _ := histogramStats(t, metrics.FirebaseDeviceSendDurationSeconds)

	s.Send(model.NewDefaultMessage("mytopic", "hi"), newTestPublisher())
	s.Send(model.NewDefaultMessage("nodevices", "hi"), newTestPublisher()) // Looked up, but not a message with devices
	waitFor(t, func() bool {
		count, _ := histogramStats(t, metrics.FirebaseDeviceSendDurationSeconds)
		return count == sends+3
	})
	lookupsAfter, _ := histogramStats(t, metrics.FirebaseDeviceLookupDurationSeconds)
	messagesAfter, devicesAfter := histogramStats(t, metrics.FirebaseDevicesPerMessage)
	waitsAfter, _ := histogramStats(t, metrics.FirebaseDeviceQueueWaitSeconds)
	require.Equal(t, lookups+2, lookupsAfter)
	require.Equal(t, messages+1, messagesAfter)
	require.Equal(t, devices+3, devicesAfter)
	require.Equal(t, waits+3, waitsAfter)
}

func TestService_MetricsDevicesPerMessageExcludesDenied(t *testing.T) {
	sender := newTestSender()
	store := newTestStore(t)
	s := NewService(sender, store, &testUsers{denied: "secret"}, testBaseURL)
	t.Cleanup(s.Close)
	registerTestDevice(t, store, "ios1", device.PlatformIOS, "mytopic", "secret")
	registerTestDevice(t, store, "android1", device.PlatformAndroid, "mytopic", "secret")
	registerTestDevice(t, store, "android2", device.PlatformAndroid, "secret")
	messages, devices := histogramStats(t, metrics.FirebaseDevicesPerMessage)
	zeros := histogramBucket(t, metrics.FirebaseDevicesPerMessage, 0)

	s.Send(model.NewDefaultMessage("secret", "hi"), newTestPublisher())
	s.Send(model.NewDefaultMessage("mytopic", "hi"), newTestPublisher())
	waitFor(t, func() bool {
		return len(sender.FIDs()) == 2
	})
	require.Equal(t, []string{"android1", "ios1"}, sender.FIDs())
	messagesAfter, devicesAfter := histogramStats(t, metrics.FirebaseDevicesPerMessage)
	require.Equal(t, messages+2, messagesAfter) // A message nobody may read counts, with no devices
	require.Equal(t, devices+2, devicesAfter)
	require.Equal(t, zeros+1, histogramBucket(t, metrics.FirebaseDevicesPerMessage, 0)) // In its own bucket, not with the 1s
}

func TestService_MetricsQueueDepth(t *testing.T) {
	sender := newTestSender()
	sender.block = make(chan struct{})
	s := newTestService(t, sender)
	depth := testutil.ToFloat64(metrics.FirebaseDeviceQueueDepth)
	for i := 0; i < 3; i++ {
		s.enqueue(newTestJob("same-device", time.Now())) // One worker: the first send blocks, two wait
	}
	waitFor(t, func() bool {
		return testutil.ToFloat64(metrics.FirebaseDeviceQueueDepth) == depth+2
	})
	close(sender.block)
	waitFor(t, func() bool {
		return len(sender.FIDs()) == 3
	})
	require.Equal(t, depth, testutil.ToFloat64(metrics.FirebaseDeviceQueueDepth))
}

func TestService_WorkerIndexStable(t *testing.T) {
	require.Equal(t, workerIndex("d_abc"), workerIndex("d_abc"))
	seen := make(map[int]bool)
	for i := 0; i < 1000; i++ {
		index := workerIndex(util.RandomStringPrefix("d_", 26))
		require.True(t, index >= 0 && index < workerCount)
		seen[index] = true
	}
	require.Greater(t, len(seen), workerCount/2)
}

// newTestService returns a service without a device store, sending to the given fake sender
func newTestService(t *testing.T, sender *testSender) *Service {
	s := NewService(sender, nil, nil, testBaseURL)
	t.Cleanup(s.Close)
	return s
}

func newTestJob(fid string, queued time.Time) *sendJob {
	return &sendJob{
		publisher: newTestPublisher(),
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
	store, _ := newTestStoreWithDB(t)
	return store
}

// newTestStoreWithDB is newTestStore, along with its database
func newTestStoreWithDB(t *testing.T) (*device.Store, *db.DB) {
	d, err := user.OpenSQLite(filepath.Join(t.TempDir(), "user.db"))
	require.Nil(t, err)
	t.Cleanup(func() {
		d.Close()
	})
	_, err = user.NewSQLiteManager(d, "", &user.Config{})
	require.Nil(t, err)
	return device.NewSQLiteStore(d), d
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

// histogramStats returns the number of observations of a histogram, and their sum
func histogramStats(t *testing.T, histogram prometheus.Histogram) (count uint64, sum float64) {
	registry := prometheus.NewRegistry()
	require.Nil(t, registry.Register(histogram))
	families, err := registry.Gather()
	require.Nil(t, err)
	require.Len(t, families, 1)
	h := families[0].GetMetric()[0].GetHistogram()
	return h.GetSampleCount(), h.GetSampleSum()
}

// histogramBucket returns the cumulative count of a histogram's bucket with the given upper bound
func histogramBucket(t *testing.T, histogram prometheus.Histogram, upperBound float64) uint64 {
	registry := prometheus.NewRegistry()
	require.Nil(t, registry.Register(histogram))
	families, err := registry.Gather()
	require.Nil(t, err)
	require.Len(t, families, 1)
	for _, bucket := range families[0].GetMetric()[0].GetHistogram().GetBucket() {
		if bucket.GetUpperBound() == upperBound {
			return bucket.GetCumulativeCount()
		}
	}
	require.Failf(t, "no such bucket", "histogram has no bucket with upper bound %v", upperBound)
	return 0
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

func TestService_PublisherBudgetLimitsSends(t *testing.T) {
	sender := newTestSender()
	store := newTestStore(t)
	s := NewService(sender, store, nil, testBaseURL)
	t.Cleanup(s.Close)
	registerTestDevice(t, store, "a1", device.PlatformAndroid, "small")
	registerTestDevice(t, store, "a2", device.PlatformAndroid, "small")
	registerTestDevice(t, store, "b1", device.PlatformAndroid, "big")
	registerTestDevice(t, store, "b2", device.PlatformAndroid, "big")
	registerTestDevice(t, store, "b3", device.PlatformAndroid, "big")
	limitedBefore := testutil.ToFloat64(metrics.FirebaseDeviceSends.WithLabelValues(device.PlatformAndroid, ResultLimited))

	// All or nothing: a message the budget can't cover for every device goes to none of them
	publisher := &testPublisher{left: 4}
	s.Send(model.NewDefaultMessage("big", "hi"), publisher)
	s.Send(model.NewDefaultMessage("small", "hi"), publisher)
	s.Send(model.NewDefaultMessage("big", "hi"), publisher)
	s.Close() // Drains the queues
	require.Equal(t, []string{"b1", "b2", "b3"}, sender.FIDs())
	require.Equal(t, 1, publisher.Left())
	require.Equal(t, limitedBefore+5, testutil.ToFloat64(metrics.FirebaseDeviceSends.WithLabelValues(device.PlatformAndroid, ResultLimited)))
}

func TestService_QuotaExceededReportedToPublisher(t *testing.T) {
	sender := newTestSender()
	store := newTestStore(t)
	s := NewService(sender, store, nil, testBaseURL)
	t.Cleanup(s.Close)
	registerTestDevice(t, store, "a1", device.PlatformAndroid, "mytopic")
	registerTestDevice(t, store, "a2", device.PlatformAndroid, "mytopic")
	sender.SetResult("a2", ResultQuotaExceeded)

	publisher := newTestPublisher()
	s.Send(model.NewDefaultMessage("mytopic", "hi"), publisher)
	waitFor(t, func() bool {
		return len(sender.FIDs()) == 2
	})
	waitFor(t, func() bool {
		return publisher.QuotaExceededCount() == 1
	})
}

// testPublisher is a Publisher with a fixed number of device sends left, that counts the quota exceeded reports
type testPublisher struct {
	left          int
	quotaExceeded int
	mu            sync.Mutex
}

func newTestPublisher() *testPublisher {
	return &testPublisher{
		left: 1000,
	}
}

func (p *testPublisher) AllowDeviceSends(n int) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if n > p.left {
		return false
	}
	p.left -= n
	return true
}

func (p *testPublisher) Left() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.left
}

func (p *testPublisher) QuotaExceeded() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.quotaExceeded++
}

func (p *testPublisher) QuotaExceededCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.quotaExceeded
}

func TestService_ProbeStale(t *testing.T) {
	sender := newTestSender()
	store, d := newTestStoreWithDB(t)
	s := NewService(sender, store, nil, testBaseURL)
	t.Cleanup(s.Close)
	registerTestDevice(t, store, "alive", device.PlatformIOS, "mytopic")
	registerTestDevice(t, store, "uninstalled", device.PlatformIOS, "mytopic")
	registerTestDevice(t, store, "junk", device.PlatformAndroid)
	registerTestDevice(t, store, "fcm-down", device.PlatformAndroid, "mytopic")
	sender.SetProbeResult("uninstalled", ResultUnregistered)
	sender.SetProbeResult("junk", ResultInvalidArgument)
	sender.SetProbeResult("fcm-down", ResultUnavailable)

	// Devices that FCM says are gone are removed; all others are touched, so they are not probed again for a while,
	// and a device that keeps failing (e.g. FCM is down for it) can't block the ones behind it
	_, err := d.Exec(fmt.Sprintf("UPDATE device SET updated_at = %d", time.Now().Add(-40*24*time.Hour).Unix()))
	require.Nil(t, err)
	before := time.Now().Add(-30 * 24 * time.Hour)
	s.ProbeStale(before, 100)
	require.Equal(t, []string{"alive", "fcm-down", "junk", "uninstalled"}, sender.Probed())
	require.Empty(t, sender.FIDs()) // Probes are never sent
	stale, err := store.StaleDeviceDelivery(context.Background(), before, 100)
	require.Nil(t, err)
	require.Empty(t, stale)
	count, err := store.Count()
	require.Nil(t, err)
	require.Equal(t, 2, count)
}

func TestService_ProbeStaleOneAtATime(t *testing.T) {
	sender := newTestSender()
	store, d := newTestStoreWithDB(t)
	s := NewService(sender, store, nil, testBaseURL)
	t.Cleanup(s.Close)
	registerTestDevice(t, store, "alive", device.PlatformIOS, "mytopic")
	_, err := d.Exec(fmt.Sprintf("UPDATE device SET updated_at = %d", time.Now().Add(-40*24*time.Hour).Unix()))
	require.Nil(t, err)

	// A run that is still going (e.g. FCM is slow) is not joined by another one
	s.probing.Store(true)
	s.ProbeStale(time.Now().Add(-30*24*time.Hour), 100)
	require.Empty(t, sender.Probed())
	s.probing.Store(false)
	s.ProbeStale(time.Now().Add(-30*24*time.Hour), 100)
	require.Equal(t, []string{"alive"}, sender.Probed())
}

func TestService_ProbeStaleNoWritesAfterClose(t *testing.T) {
	sender := newTestSender()
	sender.validate = make(chan struct{})
	store, d := newTestStoreWithDB(t)
	s := NewService(sender, store, nil, testBaseURL)
	registerTestDevice(t, store, "uninstalled", device.PlatformIOS, "mytopic")
	sender.SetProbeResult("uninstalled", ResultUnregistered)
	_, err := d.Exec(fmt.Sprintf("UPDATE device SET updated_at = %d", time.Now().Add(-40*24*time.Hour).Unix()))
	require.Nil(t, err)

	// A probe that is still out when the service closes leaves the database alone (Server.Stop closes it next)
	go s.ProbeStale(time.Now().Add(-30*24*time.Hour), 100)
	waitFor(t, func() bool {
		return len(sender.Probed()) == 1
	})
	go func() {
		time.Sleep(100 * time.Millisecond)
		close(sender.validate)
	}()
	s.Close()
	time.Sleep(300 * time.Millisecond) // The probe is long back
	count, err := store.Count()
	require.Nil(t, err)
	require.Equal(t, 1, count)
}
