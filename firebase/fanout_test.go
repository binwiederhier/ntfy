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
// the message's token (ResultOK by default)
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
	if result, ok := s.results[m.Token]; ok {
		return result, errors.New(result)
	}
	return ResultOK, nil
}

func (s *testSender) SetResult(token, result string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.results[token] = result
}

func (s *testSender) Tokens() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	tokens := make([]string, 0, len(s.messages))
	for _, m := range s.messages {
		tokens = append(tokens, m.Token)
	}
	sort.Strings(tokens)
	return tokens
}

func (s *testSender) Messages() []*messaging.Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append(make([]*messaging.Message, 0), s.messages...)
}

func TestFanout_DeadTokens(t *testing.T) {
	sender := newTestSender()
	store := newTestStore(t)
	f := NewFanout(sender, store, nil, testTokenBaseURL)
	t.Cleanup(f.Close)
	unavailableBefore := testutil.ToFloat64(metrics.FirebaseTokenSends.WithLabelValues(device.PlatformIOS, ResultUnavailable))
	registerTestDevice(t, store, "unregistered", device.PlatformAndroid, "mytopic")
	registerTestDevice(t, store, "invalid-token", device.PlatformAndroid, "mytopic")
	registerTestDevice(t, store, "invalid-argument", device.PlatformAndroid, "mytopic")
	registerTestDevice(t, store, "unavailable", device.PlatformIOS, "mytopic")
	sender.SetResult("unregistered", ResultUnregistered)
	sender.SetResult("invalid-token", ResultInvalidToken)
	sender.SetResult("invalid-argument", ResultInvalidArgument) // Our bug, not the token's
	sender.SetResult("unavailable", ResultUnavailable)

	f.Send(model.NewDefaultMessage("mytopic", "hi"))
	waitFor(t, func() bool {
		count, err := store.Count()
		return err == nil && count == 2
	})
	targets, err := store.TargetsForTopic("mytopic")
	require.Nil(t, err)
	tokens := make([]string, 0)
	for _, target := range targets {
		tokens = append(tokens, target.FCMToken)
	}
	sort.Strings(tokens)
	require.Equal(t, []string{"invalid-argument", "unavailable"}, tokens)
	require.Equal(t, unavailableBefore+1, testutil.ToFloat64(metrics.FirebaseTokenSends.WithLabelValues(device.PlatformIOS, ResultUnavailable)))
}

func TestFanout_FleetGuard(t *testing.T) {
	guard := &deleteGuard{}
	now := time.Now()
	for i := 0; i < guardMinSends; i++ {
		guard.Record(false, now)
	}
	require.True(t, guard.DeleteAllowed(now))
	for i := 0; i < guardMinSends; i++ {
		guard.Record(true, now) // Half of the sends fail permanently: a bug or an outage, not dead tokens
	}
	require.False(t, guard.DeleteAllowed(now))
	require.False(t, guard.DeleteAllowed(now.Add(guardWindow))) // The next window remembers it
	require.True(t, guard.DeleteAllowed(now.Add(2*guardWindow)))

	// Few sends: a single dead token is not a fleet problem
	guard = &deleteGuard{}
	guard.Record(true, now)
	require.True(t, guard.DeleteAllowed(now))
}

func TestFanout_ProjectQuotaPauses(t *testing.T) {
	f := newTestFanout(t, newTestSender())
	now := time.Now()
	f.handleResult(newTestJob("t1", now), ResultQuotaExceeded, nil, now)
	until := f.pausedUntilTime()
	require.GreaterOrEqual(t, until.Sub(now), fanoutPauseMin)
	require.Less(t, until.Sub(now), 2*fanoutPauseMin)

	f.handleResult(newTestJob("t1", now), ResultQuotaExceeded, nil, now)
	require.GreaterOrEqual(t, f.pausedUntilTime().Sub(now), 2*fanoutPauseMin) // Doubled

	for i := 0; i < 10; i++ {
		f.handleResult(newTestJob("t1", now), ResultQuotaExceeded, nil, now)
	}
	require.Less(t, f.pausedUntilTime().Sub(now), fanoutPauseMax+fanoutPauseMax/4) // Capped, plus jitter

	f.handleResult(newTestJob("t1", now), ResultOK, nil, now)
	f.handleResult(newTestJob("t1", now), ResultQuotaExceeded, nil, now)
	require.Less(t, f.pausedUntilTime().Sub(now), 2*fanoutPauseMin) // Reset by a success
}

func TestFanout_DeviceQuotaSkipsToken(t *testing.T) {
	sender := newTestSender()
	f := newTestFanout(t, sender)
	now := time.Now()
	f.handleResult(newTestJob("t1", now), ResultDeviceQuotaExceeded, nil, now)
	require.True(t, f.skipped("d_t1", now))
	require.False(t, f.skipped("d_t2", now))
	require.False(t, f.skipped("d_t1", now.Add(fanoutDeviceSkip)))
	require.True(t, f.pausedUntilTime().IsZero()) // Other devices are not affected
}

func TestFanout_ExpiredJobDropped(t *testing.T) {
	sender := newTestSender()
	f := newTestFanout(t, sender)
	f.enqueue(newTestJob("old", time.Now().Add(-fanoutJobTTL-time.Second)))
	f.enqueue(newTestJob("new", time.Now()))
	waitFor(t, func() bool {
		return len(sender.Tokens()) == 1
	})
	time.Sleep(100 * time.Millisecond)
	require.Equal(t, []string{"new"}, sender.Tokens())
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
	for _, token := range []string{"a", "b", "c"} {
		f.enqueue(newTestJob(token, time.Now()))
	}
	f.Close()
	require.Equal(t, []string{"a", "b", "c"}, sender.Tokens())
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

// newTestServerWithFanout returns a server with a device registry and token delivery, sending to a fake
func newTestFanout(t *testing.T, sender *testSender) *Fanout {
	f := NewFanout(sender, nil, nil, testTokenBaseURL)
	t.Cleanup(f.Close)
	return f
}

func newTestJob(token string, queued time.Time) *sendJob {
	return &sendJob{
		target: &device.Target{
			DeviceID: "d_" + token,
			FCMToken: token,
			Platform: device.PlatformAndroid,
		},
		message: &messaging.Message{
			Token: token,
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

func registerTestDevice(t *testing.T, store *device.Store, token, platform string, topics ...string) {
	_, _, err := store.Register(&device.Device{
		FCMToken:          token,
		Platform:          platform,
		RequestedDelivery: device.DeliveryToken,
		Delivery:          device.DeliveryToken,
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
