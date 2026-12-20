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
	"github.com/prometheus/client_golang/prometheus"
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

	s.Send(model.NewDefaultMessage("mytopic", "hi"))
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

func TestService_DeletesAndClearsSkipIOS(t *testing.T) {
	sender := newTestSender()
	store := newTestStore(t)
	s := NewService(sender, store, nil, testBaseURL)
	t.Cleanup(s.Close)
	registerTestDevice(t, store, "ios1", device.PlatformIOS, "mytopic")
	registerTestDevice(t, store, "android1", device.PlatformAndroid, "mytopic")

	// The iOS app ignores deletes and clears, so only Android gets them
	s.Send(model.NewActionMessage(model.MessageDeleteEvent, "mytopic", "seq1"))
	s.Send(model.NewActionMessage(model.MessageClearEvent, "mytopic", "seq1"))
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

	s.Send(model.NewDefaultMessage("mytopic", "hi"))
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

	s.Send(model.NewDefaultMessage("mytopic", "hi"))
	s.Send(model.NewDefaultMessage("nodevices", "hi")) // Looked up, but not a message with devices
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

func TestService_MetricsAccessDenied(t *testing.T) {
	sender := newTestSender()
	store := newTestStore(t)
	s := NewService(sender, store, &testUsers{denied: "secret"}, testBaseURL)
	t.Cleanup(s.Close)
	registerTestDevice(t, store, "ios1", device.PlatformIOS, "mytopic", "secret")
	registerTestDevice(t, store, "android1", device.PlatformAndroid, "mytopic", "secret")
	registerTestDevice(t, store, "android2", device.PlatformAndroid, "secret")
	deniedIOS := testutil.ToFloat64(metrics.FirebaseDeviceAccessDenied.WithLabelValues(device.PlatformIOS))
	deniedAndroid := testutil.ToFloat64(metrics.FirebaseDeviceAccessDenied.WithLabelValues(device.PlatformAndroid))
	messages, devices := histogramStats(t, metrics.FirebaseDevicesPerMessage)

	s.Send(model.NewDefaultMessage("secret", "hi"))
	s.Send(model.NewDefaultMessage("mytopic", "hi"))
	waitFor(t, func() bool {
		return len(sender.FIDs()) == 2
	})
	require.Equal(t, []string{"android1", "ios1"}, sender.FIDs())
	require.Equal(t, deniedIOS+1, testutil.ToFloat64(metrics.FirebaseDeviceAccessDenied.WithLabelValues(device.PlatformIOS)))
	require.Equal(t, deniedAndroid+2, testutil.ToFloat64(metrics.FirebaseDeviceAccessDenied.WithLabelValues(device.PlatformAndroid)))
	messagesAfter, devicesAfter := histogramStats(t, metrics.FirebaseDevicesPerMessage)
	require.Equal(t, messages+2, messagesAfter) // A message nobody may read counts, with no devices
	require.Equal(t, devices+2, devicesAfter)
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
