package device_test

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"heckel.io/ntfy/v2/db"
	dbtest "heckel.io/ntfy/v2/db/test"
	"heckel.io/ntfy/v2/device"
	"heckel.io/ntfy/v2/user"
)

// forEachBackend runs f against a store on a user database, since the device tables are part of the user schema
func forEachBackend(t *testing.T, f func(t *testing.T, store *device.Store)) {
	forEachBackendWithDB(t, func(t *testing.T, store *device.Store, _ *db.DB) {
		f(t, store)
	})
}

// forEachBackendWithDB is forEachBackend, plus the database for checks the store can't make
func forEachBackendWithDB(t *testing.T, f func(t *testing.T, store *device.Store, d *db.DB)) {
	forEachBackendWithUsers(t, func(t *testing.T, store *device.Store, d *db.DB, _ *user.Manager) {
		f(t, store, d)
	})
}

// forEachBackendWithUsers is forEachBackendWithDB, plus the user manager that created the tables
func forEachBackendWithUsers(t *testing.T, f func(t *testing.T, store *device.Store, d *db.DB, manager *user.Manager)) {
	t.Run("sqlite", func(t *testing.T) {
		d, err := user.OpenSQLite(filepath.Join(t.TempDir(), "user.db"))
		require.Nil(t, err)
		manager, err := user.NewSQLiteManager(d, "", &user.Config{}) // Creates the device tables
		require.Nil(t, err)
		t.Cleanup(func() { manager.Close() })
		f(t, device.NewSQLiteStore(d), d, manager)
	})
	t.Run("postgres", func(t *testing.T) {
		d := dbtest.CreateTestPostgres(t)
		manager, err := user.NewPostgresManager(d, &user.Config{}) // Creates the device tables
		require.Nil(t, err)
		f(t, device.NewPostgresStore(d), d, manager)
	})
}

// forPostgres runs f against a store on a Postgres user database, for tests of row locks, which SQLite
// doesn't have (it locks the whole database)
func forPostgres(t *testing.T, f func(t *testing.T, store *device.Store, d *db.DB)) {
	d := dbtest.CreateTestPostgres(t)
	_, err := user.NewPostgresManager(d, &user.Config{}) // Creates the device tables
	require.Nil(t, err)
	f(t, device.NewPostgresStore(d), d)
}

func newTestDevice(fid string, topics ...string) *device.Device {
	return &device.Device{
		FID:               fid,
		Platform:          device.PlatformIOS,
		Version:           "1.9.0",
		LastIP:            "1.2.3.0",
		RequestedDelivery: device.DeliveryDevice,
		Delivery:          device.DeliveryDevice,
		Topics:            topics,
	}
}

// register looks up the row and creates or updates it, as the server does
func register(t *testing.T, store *device.Store, d *device.Device) string {
	t.Helper()
	existing, _, err := store.Lookup(d.ID, d.FID)
	require.Nil(t, err)
	if existing == "" {
		id, _, err := store.Create(d)
		require.Nil(t, err)
		return id
	}
	d.ID = existing
	_, err = store.Update(d)
	require.Nil(t, err)
	return existing
}

func targetFIDs(t *testing.T, store *device.Store, topic string) []string {
	t.Helper()
	targets, err := store.TargetsForTopic(context.Background(), topic)
	require.Nil(t, err)
	fids := make([]string, 0, len(targets))
	for _, target := range targets {
		fids = append(fids, target.FID)
	}
	return fids
}

// whileHoldingTx plays a registration running at the same time as f: it runs before in a transaction,
// runs f in the background, and once f waits for the transaction's locks, runs after and commits
func whileHoldingTx(t *testing.T, d *db.DB, before func(tx *sql.Tx), f func() error, after func(tx *sql.Tx)) error {
	t.Helper()
	tx, err := d.Primary().Begin()
	require.Nil(t, err)
	defer tx.Rollback()
	before(tx)
	done := make(chan error, 1)
	go func() {
		done <- f()
	}()
	time.Sleep(300 * time.Millisecond) // Until f waits for the transaction's locks
	if after != nil {
		after(tx)
	}
	require.Nil(t, tx.Commit())
	return <-done
}

// holdDeviceRowThenReplaceTopics plays a registration of the device that runs at the same time as f: it locks
// the device row, waits until f is blocked on it, and then replaces the device's topics
func holdDeviceRowThenReplaceTopics(t *testing.T, d *db.DB, id string, f func() error) {
	t.Helper()
	tx, err := d.Primary().Begin()
	require.Nil(t, err)
	defer tx.Rollback()
	_, err = tx.Exec(`UPDATE device SET updated_at = updated_at + 1 WHERE id = $1`, id)
	require.Nil(t, err)
	done := make(chan error, 1)
	go func() {
		done <- f()
	}()
	time.Sleep(300 * time.Millisecond) // Until f waits for the device row
	_, err = tx.Exec(`DELETE FROM device_topic WHERE device_id = $1`, id)
	require.Nil(t, err)
	require.Nil(t, tx.Commit())
	require.Nil(t, <-done)
}

func TestStoreCreate(t *testing.T) {
	forEachBackend(t, func(t *testing.T, store *device.Store) {
		d := newTestDevice("fid1", "alerts", "news")
		d.UserID = "u_1234"
		id, requestedDelivery, err := store.Create(d)
		require.Nil(t, err)
		require.Equal(t, device.DeliveryDevice, requestedDelivery)
		require.True(t, strings.HasPrefix(id, "d_"))
		require.Len(t, id, 26)
		require.Regexp(t, "^"+device.IDPattern+"$", id)

		targets, err := store.TargetsForTopic(context.Background(), "news")
		require.Nil(t, err)
		require.Len(t, targets, 1)
		require.Equal(t, id, targets[0].DeviceID)
		require.Equal(t, "fid1", targets[0].FID)
		require.Equal(t, device.PlatformIOS, targets[0].Platform)
		require.Equal(t, "u_1234", targets[0].UserID)

		require.Equal(t, []string{"fid1"}, targetFIDs(t, store, "alerts"))
		require.Empty(t, targetFIDs(t, store, "other"))
		count, err := store.Count()
		require.Nil(t, err)
		require.Equal(t, 1, count)
	})
}

func TestStoreCountGroups(t *testing.T) {
	forEachBackendWithDB(t, func(t *testing.T, store *device.Store, d *db.DB) {
		counts, err := store.CountGroups(time.Now().Add(-24 * time.Hour))
		require.Nil(t, err)
		require.Empty(t, counts)

		// Two iOS devices on device delivery that got messages to their FID, registered just now
		for _, fid := range []string{"fid1", "fid2"} {
			dev := newTestDevice(fid, "alerts")
			dev.Received = &device.Received{Device: 3}
			register(t, store, dev)
		}

		// An iOS device asked for device delivery, created two days ago and registered an hour ago, still on topics
		stuck := newTestDevice("fid3", "alerts")
		stuck.Delivery = device.DeliveryTopic
		stuck.Received = &device.Received{Topic: 2, Device: 1}
		stuckID := register(t, store, stuck)
		setTimes(t, d, stuckID, 48*time.Hour, time.Hour)

		// An Android device on topics that reports no counts, last seen three days ago
		android := newTestDevice("fid4")
		android.Platform = device.PlatformAndroid
		android.Version = "1.26.0"
		android.RequestedDelivery = device.DeliveryTopic
		android.Delivery = device.DeliveryTopic
		androidID := register(t, store, android)
		setTimes(t, d, androidID, 72*time.Hour, 72*time.Hour)

		counts, err = store.CountGroups(time.Now().Add(-24 * time.Hour))
		require.Nil(t, err)
		sort.Slice(counts, func(i, j int) bool {
			return counts[i].Count > counts[j].Count || (counts[i].Count == counts[j].Count && counts[i].Delivery+counts[i].Platform < counts[j].Delivery+counts[j].Platform)
		})
		require.Equal(t, []*device.GroupCount{
			{
				Platform:          device.PlatformIOS,
				Version:           "1.9.0",
				RequestedDelivery: device.DeliveryDevice,
				Delivery:          device.DeliveryDevice,
				Active:            true,
				New:               true,
				Received:          device.ReceivedDevice,
				Count:             2,
			},
			{
				Platform:          device.PlatformAndroid,
				Version:           "1.26.0",
				RequestedDelivery: device.DeliveryTopic,
				Delivery:          device.DeliveryTopic,
				Active:            false,
				New:               false,
				Received:          device.ReceivedUnreported,
				Count:             1,
			},
			{
				Platform:          device.PlatformIOS,
				Version:           "1.9.0",
				RequestedDelivery: device.DeliveryDevice,
				Delivery:          device.DeliveryTopic,
				Active:            true,
				New:               false,
				Received:          device.ReceivedBoth,
				Count:             1,
			},
		}, counts)
	})
}

func TestStoreCountGroupsUnreported(t *testing.T) {
	forEachBackendWithDB(t, func(t *testing.T, store *device.Store, d *db.DB) {
		// An app that sends no counts, e.g. an old version
		register(t, store, newTestDevice("fid1"))

		// An app that reported counts a month ago, and was then probed: the probe makes it registered now, but
		// its counts are not current
		probed := newTestDevice("fid2")
		probed.Received = &device.Received{Topic: 5}
		probedID := register(t, store, probed)
		setTimes(t, d, probedID, 60*24*time.Hour, 30*24*time.Hour)
		require.Nil(t, store.Touch(context.Background(), probedID, "fid2", time.Now()))

		counts, err := store.CountGroups(time.Now().Add(-24 * time.Hour))
		require.Nil(t, err)
		received := make(map[string]int)
		for _, c := range counts {
			require.True(t, c.Active)
			received[c.Received] += c.Count
		}
		require.Equal(t, map[string]int{device.ReceivedUnreported: 2}, received)
	})
}

// setTimes moves the device's creation and last registration into the past
func setTimes(t *testing.T, d *db.DB, id string, createdAgo, updatedAgo time.Duration) {
	t.Helper()
	now := time.Now()
	_, err := d.Exec(fmt.Sprintf("UPDATE device SET created_at = %d, updated_at = %d WHERE id = '%s'", now.Add(-createdAgo).Unix(), now.Add(-updatedAgo).Unix(), id))
	require.Nil(t, err)
}

func TestStoreTargetsCarryUser(t *testing.T) {
	forEachBackendWithUsers(t, func(t *testing.T, store *device.Store, _ *db.DB, manager *user.Manager) {
		require.Nil(t, manager.AddUser("phil", "phil", user.RoleAdmin, false, false))
		require.Nil(t, manager.AddUser("ben", "ben", user.RoleUser, false, false))
		phil, err := manager.User("phil")
		require.Nil(t, err)
		ben, err := manager.User("ben")
		require.Nil(t, err)
		users := map[string]string{
			"fid-phil": phil.ID,
			"fid-ben":  ben.ID,
			"fid-gone": "u_doesnotexist",
			"fid-anon": "",
		}
		for fid, userID := range users {
			d := newTestDevice(fid, "news")
			d.UserID = userID
			register(t, store, d)
		}
		require.Nil(t, manager.MarkUserRemoved(ben))

		targets, err := store.TargetsForTopic(context.Background(), "news")
		require.Nil(t, err)
		require.Len(t, targets, 4)
		byFID := make(map[string]*device.Target)
		for _, target := range targets {
			byFID[target.FID] = target
		}
		require.Equal(t, "phil", byFID["fid-phil"].UserName)
		require.Equal(t, string(user.RoleAdmin), byFID["fid-phil"].UserRole)
		require.Equal(t, phil.SyncTopic, byFID["fid-phil"].UserSyncTopic)
		for _, fid := range []string{"fid-ben", "fid-gone", "fid-anon"} {
			require.Equal(t, "", byFID[fid].UserName, fid) // Deleted, unknown and anonymous devices read as anonymous
			require.Equal(t, "", byFID[fid].UserRole, fid)
		}
	})
}

func TestStoreUpdateReplacesTopicsAndFID(t *testing.T) {
	forEachBackend(t, func(t *testing.T, store *device.Store) {
		id := register(t, store, newTestDevice("fid1", "alerts", "news"))

		d := newTestDevice("fid1b", "news", "backups")
		d.ID = id
		id2 := register(t, store, d)
		require.Equal(t, id, id2)

		require.Empty(t, targetFIDs(t, store, "alerts"))
		require.Equal(t, []string{"fid1b"}, targetFIDs(t, store, "news"))
		require.Equal(t, []string{"fid1b"}, targetFIDs(t, store, "backups"))
		count, err := store.Count()
		require.Nil(t, err)
		require.Equal(t, 1, count)
	})
}

func TestStoreRegisterWithoutIDReusesFIDRow(t *testing.T) {
	forEachBackend(t, func(t *testing.T, store *device.Store) {
		id := register(t, store, newTestDevice("fid1", "alerts"))
		id2 := register(t, store, newTestDevice("fid1", "news"))
		require.Equal(t, id, id2)
		require.Empty(t, targetFIDs(t, store, "alerts"))
		require.Equal(t, []string{"fid1"}, targetFIDs(t, store, "news"))
	})
}

func TestStoreRegisterUnknownIDCreatesNewRow(t *testing.T) {
	forEachBackend(t, func(t *testing.T, store *device.Store) {
		d := newTestDevice("fid1", "alerts")
		d.ID = "d_unknownunknownunknownun"
		id := register(t, store, d)
		require.NotEqual(t, d.ID, id)
		require.True(t, strings.HasPrefix(id, "d_"))
		require.Equal(t, []string{"fid1"}, targetFIDs(t, store, "alerts"))
	})
}

func TestStoreUpdateFIDMovesFromOtherRow(t *testing.T) {
	forEachBackend(t, func(t *testing.T, store *device.Store) {
		idA := register(t, store, newTestDevice("fidA", "alerts"))
		idB := register(t, store, newTestDevice("fidB", "news"))

		// Device A now has B's FID: B's row goes, A keeps its ID
		d := newTestDevice("fidB", "alerts")
		d.ID = idA
		id := register(t, store, d)
		require.Equal(t, idA, id)

		require.Empty(t, targetFIDs(t, store, "news"))
		require.Equal(t, []string{"fidB"}, targetFIDs(t, store, "alerts"))
		existing, _, err := store.Lookup(idB, "")
		require.Nil(t, err)
		require.Equal(t, "", existing)
		count, err := store.Count()
		require.Nil(t, err)
		require.Equal(t, 1, count)
	})
}

func TestStoreLookup(t *testing.T) {
	forEachBackend(t, func(t *testing.T, store *device.Store) {
		id := register(t, store, newTestDevice("fid1", "alerts"))

		existing, existingFID, err := store.Lookup(id, "other")
		require.Nil(t, err)
		require.Equal(t, id, existing)
		require.Equal(t, "fid1", existingFID) // The row's FID, not the one asked for

		existing, existingFID, err = store.Lookup("", "fid1")
		require.Nil(t, err)
		require.Equal(t, id, existing)
		require.Equal(t, "fid1", existingFID)

		existing, _, err = store.Lookup("d_unknownunknownunknownun", "fid1")
		require.Nil(t, err)
		require.Equal(t, id, existing)

		existing, _, err = store.Lookup("", "fid2")
		require.Nil(t, err)
		require.Equal(t, "", existing)
	})
}

func TestStoreTargetsFollowClientDelivery(t *testing.T) {
	forEachBackend(t, func(t *testing.T, store *device.Store) {
		// Sends follow what the app does, not what the server wants
		register(t, store, newTestDevice("fid1", "alerts"))
		d := newTestDevice("fid2", "alerts")
		d.Delivery = device.DeliveryTopic
		register(t, store, d)
		d = newTestDevice("fid3", "alerts")
		d.RequestedDelivery = device.DeliveryTopic
		register(t, store, d)
		require.ElementsMatch(t, []string{"fid1", "fid3"}, targetFIDs(t, store, "alerts"))
	})
}

func TestStoreUpdateKeepsServerDelivery(t *testing.T) {
	forEachBackend(t, func(t *testing.T, store *device.Store) {
		// The default only applies to a new row: an update never overwrites what the server wants
		d := newTestDevice("fid1", "alerts")
		d.RequestedDelivery = device.DeliveryTopic
		d.Delivery = device.DeliveryTopic
		id, requestedDelivery, err := store.Create(d)
		require.Nil(t, err)
		require.Equal(t, device.DeliveryTopic, requestedDelivery)

		d = newTestDevice("fid1", "alerts")
		d.ID = id
		d.RequestedDelivery = device.DeliveryDevice
		d.Delivery = device.DeliveryTopic
		requestedDelivery, err = store.Update(d)
		require.Nil(t, err)
		require.Equal(t, device.DeliveryTopic, requestedDelivery)
		require.Empty(t, targetFIDs(t, store, "alerts"))

		// The app reports device: sends follow the client, the server value stays
		d.Delivery = device.DeliveryDevice
		requestedDelivery, err = store.Update(d)
		require.Nil(t, err)
		require.Equal(t, device.DeliveryTopic, requestedDelivery)
		require.Equal(t, []string{"fid1"}, targetFIDs(t, store, "alerts"))
	})
}

func TestStoreRemoveDeletesTopics(t *testing.T) {
	forEachBackendWithDB(t, func(t *testing.T, store *device.Store, d *db.DB) {
		// Topic rows must go with their device even where ON DELETE CASCADE is not enforced: SQLite
		// enables foreign keys per connection, and a pool has many. Holding the connection that has them
		// makes the store use another one.
		conn, err := d.Primary().Conn(context.Background())
		require.Nil(t, err)
		defer conn.Close()
		idA := register(t, store, newTestDevice("fidA", "alerts"))
		register(t, store, newTestDevice("fidC", "alerts"))
		idD := register(t, store, newTestDevice("fidD", "news"))
		require.Nil(t, store.Remove(idA))
		moved := newTestDevice("fidC", "news") // D now has C's FID: C's row goes
		moved.ID = idD
		register(t, store, moved)

		var topics int
		require.Nil(t, d.QueryRow("SELECT COUNT(*) FROM device_topic").Scan(&topics))
		require.Equal(t, 1, topics)
	})
}

func TestStoreUpdateFailsIfGone(t *testing.T) {
	forEachBackend(t, func(t *testing.T, store *device.Store) {
		// The caller checked the limits for an update, but the device was deleted since: no new row
		d := newTestDevice("fid1", "alerts")
		d.ID = register(t, store, d)
		require.Nil(t, store.Remove(d.ID))
		_, err := store.Update(d)
		require.ErrorIs(t, err, device.ErrNotFound)
		count, err := store.Count()
		require.Nil(t, err)
		require.Equal(t, 0, count)
	})
}

func TestStoreCreateFailsIfFIDExists(t *testing.T) {
	forEachBackend(t, func(t *testing.T, store *device.Store) {
		// The caller checked the limits for a new device, but another registration created the FID's row since
		id := register(t, store, newTestDevice("fid1", "alerts"))
		_, _, err := store.Create(newTestDevice("fid1", "news"))
		require.ErrorIs(t, err, device.ErrExists)
		existing, _, err := store.Lookup("", "fid1")
		require.Nil(t, err)
		require.Equal(t, id, existing)
		require.Equal(t, []string{"fid1"}, targetFIDs(t, store, "alerts"))
		require.Empty(t, targetFIDs(t, store, "news"))
	})
}

// A registration locks the device row before its topic rows. Remove and the FID move must lock them in
// the same order, or a registration running at the same time deadlocks with them.
func TestStoreRemoveWhileRegisteringDoesNotDeadlock(t *testing.T) {
	forPostgres(t, func(t *testing.T, store *device.Store, d *db.DB) {
		id := register(t, store, newTestDevice("fid1", "alerts"))
		holdDeviceRowThenReplaceTopics(t, d, id, func() error {
			return store.Remove(id)
		})
		count, err := store.Count()
		require.Nil(t, err)
		require.Equal(t, 0, count)
	})
}

func TestStoreFIDMoveWhileRegisteringDoesNotDeadlock(t *testing.T) {
	forPostgres(t, func(t *testing.T, store *device.Store, d *db.DB) {
		idB := register(t, store, newTestDevice("fidB", "alerts"))
		idD := register(t, store, newTestDevice("fidD", "news"))
		moved := newTestDevice("fidB", "news") // D now has B's FID: B's row goes
		moved.ID = idD
		holdDeviceRowThenReplaceTopics(t, d, idB, func() error {
			_, err := store.Update(moved)
			return err
		})
		require.Empty(t, targetFIDs(t, store, "alerts"))
		require.Equal(t, []string{"fidB"}, targetFIDs(t, store, "news"))
	})
}

// Another registration takes the FID between Update's delete of other rows holding it and its own
// update: the unique FID makes the update fail, which must be a conflict the app retries, not a 500
func TestStoreUpdateFIDTakenConcurrentlyConflicts(t *testing.T) {
	forPostgres(t, func(t *testing.T, store *device.Store, d *db.DB) {
		idA := register(t, store, newTestDevice("fidA", "alerts"))
		moved := newTestDevice("fidX", "alerts")
		moved.ID = idA
		err := whileHoldingTx(t, d, func(tx *sql.Tx) {
			_, err := tx.Exec(`INSERT INTO device (id, fid, platform, version, user_id, last_ip, requested_delivery, delivery, created_at, updated_at) VALUES ('d_xxxxxxxxxxxxxxxxxxxxxxxx', 'fidX', 'ios', '1.9.0', '', '', 'device', 'device', 0, 0)`)
			require.Nil(t, err)
		}, func() error {
			_, err := store.Update(moved)
			return err
		}, nil)
		require.ErrorIs(t, err, device.ErrExists)
	})
}

// Two devices swap FIDs at the same time: each deletes the other's row, then waits for its own, and
// Postgres aborts one of them. That must be a conflict the app retries, not a 500.
func TestStoreUpdateFIDSwapConflicts(t *testing.T) {
	forPostgres(t, func(t *testing.T, store *device.Store, d *db.DB) {
		idA := register(t, store, newTestDevice("fidA", "alerts"))
		idB := register(t, store, newTestDevice("fidB", "news"))
		moved := newTestDevice("fidB", "alerts") // A takes B's FID ...
		moved.ID = idA
		err := whileHoldingTx(t, d, func(tx *sql.Tx) {
			_, err := tx.Exec(`DELETE FROM device WHERE fid = 'fidA' AND id <> $1`, idB) // ... while B takes A's
			require.Nil(t, err)
		}, func() error {
			_, err := store.Update(moved)
			return err
		}, func(tx *sql.Tx) {
			_, err := tx.Exec(`UPDATE device SET fid = 'fidA' WHERE id = $1`, idB)
			require.Nil(t, err) // f waited first, so Postgres aborts f, not this
		})
		require.ErrorIs(t, err, device.ErrExists)
	})
}

func TestStoreRemove(t *testing.T) {
	forEachBackend(t, func(t *testing.T, store *device.Store) {
		id := register(t, store, newTestDevice("fid1", "alerts"))
		register(t, store, newTestDevice("fid2", "alerts"))

		require.Nil(t, store.Remove(id))
		require.Equal(t, []string{"fid2"}, targetFIDs(t, store, "alerts"))
		count, err := store.Count()
		require.Nil(t, err)
		require.Equal(t, 1, count)
	})
}

func TestStoreRemoveWithFID(t *testing.T) {
	forEachBackendWithDB(t, func(t *testing.T, store *device.Store, d *db.DB) {
		id := register(t, store, newTestDevice("fid1", "alerts"))

		// The device got a new FID since the send: the row stays
		moved := newTestDevice("fid2", "alerts")
		moved.ID = id
		register(t, store, moved)
		require.Nil(t, store.RemoveWithFID(context.Background(), id, "fid1"))
		require.Equal(t, []string{"fid2"}, targetFIDs(t, store, "alerts"))

		// The FID is still the device's: the row and its topics go
		require.Nil(t, store.RemoveWithFID(context.Background(), id, "fid2"))
		require.Empty(t, targetFIDs(t, store, "alerts"))
		count, err := store.Count()
		require.Nil(t, err)
		require.Equal(t, 0, count)
		var topics int
		require.Nil(t, d.QueryRow("SELECT COUNT(*) FROM device_topic").Scan(&topics))
		require.Equal(t, 0, topics)
	})
}

func TestStoreCountEmpty(t *testing.T) {
	forEachBackend(t, func(t *testing.T, store *device.Store) {
		count, err := store.Count()
		require.Nil(t, err)
		require.Equal(t, 0, count)
	})
}

func TestStoreTargetsForTopicContext(t *testing.T) {
	forEachBackend(t, func(t *testing.T, store *device.Store) {
		// The lookup gives up with its context, so a stalled database doesn't pile up publish goroutines
		register(t, store, newTestDevice("fid1", "alerts"))
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := store.TargetsForTopic(ctx, "alerts")
		require.ErrorIs(t, err, context.Canceled)
	})
}

func TestStoreProbeQueriesContext(t *testing.T) {
	forEachBackend(t, func(t *testing.T, store *device.Store) {
		// The leader's probe queries give up with their context, so a stalled database doesn't hold up probing
		id := register(t, store, newTestDevice("fid1", "alerts"))
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := store.StaleDeviceDelivery(ctx, time.Now(), 10)
		require.ErrorIs(t, err, context.Canceled)
		require.ErrorIs(t, store.Touch(ctx, id, "fid1", time.Now()), context.Canceled)
		require.ErrorIs(t, store.RemoveWithFID(ctx, id, "fid1"), context.Canceled)
	})
}

func TestStoreTargetsForTopicNoDeviceTableScan(t *testing.T) {
	forPostgres(t, func(t *testing.T, store *device.Store, d *db.DB) {
		// Many devices on one topic, none of them on device delivery yet (as at launch)
		_, err := d.Exec(`
			INSERT INTO device (id, fid, platform, version, user_id, last_ip, requested_delivery, delivery, created_at, updated_at)
			SELECT 'd_' || i, 'fid' || i, 'android', '1.24.0', '', '1.2.3.0', 'topic', 'topic', 0, 0
			FROM generate_series(1, 20000) i
		`)
		require.Nil(t, err)
		_, err = d.Exec(`INSERT INTO device_topic (device_id, topic) SELECT 'd_' || i, 'hot' FROM generate_series(1, 20000) i`)
		require.Nil(t, err)
		_, err = d.Exec(`ANALYZE device; ANALYZE device_topic`)
		require.Nil(t, err)
		require.Empty(t, targetFIDs(t, store, "hot"))

		// The generic plan must not scan the whole device table, for any topic
		tx, err := d.Begin()
		require.Nil(t, err)
		defer tx.Rollback()
		_, err = tx.Exec(`SET LOCAL plan_cache_mode = force_generic_plan`)
		require.Nil(t, err)
		_, err = tx.Exec(`PREPARE targets AS ` + device.PostgresSelectTargetsForTopicQuery)
		require.Nil(t, err)
		rows, err := tx.Query(`EXPLAIN EXECUTE targets('hot')`)
		require.Nil(t, err)
		defer rows.Close()
		plan := make([]string, 0)
		for rows.Next() {
			var line string
			require.Nil(t, rows.Scan(&line))
			plan = append(plan, line)
		}
		require.Nil(t, rows.Err())
		require.NotContains(t, strings.Join(plan, "\n"), "Seq Scan on device d", strings.Join(plan, "\n"))
	})
}

func TestStoreRemoveExpiredTopicDelivery(t *testing.T) {
	forEachBackendWithDB(t, func(t *testing.T, store *device.Store, d *db.DB) {
		now := time.Now()
		oldTopic := createWithAge(t, store, d, "fid1", device.DeliveryTopic, 40*24*time.Hour, "alerts")
		createWithAge(t, store, d, "fid2", device.DeliveryTopic, time.Hour, "alerts")
		createWithAge(t, store, d, "fid3", device.DeliveryDevice, 40*24*time.Hour, "alerts") // Never expires: the app left its FCM topics
		createWithAge(t, store, d, "fid4", device.DeliveryTopic, 35*24*time.Hour)

		// Only one per call with a limit of 1, the oldest first
		removed, err := store.RemoveExpiredTopicDelivery(now.Add(-30*24*time.Hour), 1)
		require.Nil(t, err)
		require.Equal(t, 1, removed)
		var gone int
		require.Nil(t, d.QueryRow(fmt.Sprintf("SELECT COUNT(*) FROM device WHERE id = '%s'", oldTopic)).Scan(&gone))
		require.Equal(t, 0, gone)
		removed, err = store.RemoveExpiredTopicDelivery(now.Add(-30*24*time.Hour), 100)
		require.Nil(t, err)
		require.Equal(t, 1, removed)
		removed, err = store.RemoveExpiredTopicDelivery(now.Add(-30*24*time.Hour), 100)
		require.Nil(t, err)
		require.Equal(t, 0, removed)

		count, err := store.Count()
		require.Nil(t, err)
		require.Equal(t, 2, count)
		var topics int
		require.Nil(t, d.QueryRow(fmt.Sprintf("SELECT COUNT(*) FROM device_topic WHERE device_id = '%s'", oldTopic)).Scan(&topics))
		require.Equal(t, 0, topics)
	})
}

func TestStoreStaleDeviceDeliveryAndTouch(t *testing.T) {
	forEachBackendWithDB(t, func(t *testing.T, store *device.Store, d *db.DB) {
		now := time.Now()
		older := createWithAge(t, store, d, "fid1", device.DeliveryDevice, 50*24*time.Hour, "alerts")
		old := createWithAge(t, store, d, "fid2", device.DeliveryDevice, 40*24*time.Hour, "alerts")
		createWithAge(t, store, d, "fid3", device.DeliveryDevice, time.Hour, "alerts")
		createWithAge(t, store, d, "fid4", device.DeliveryTopic, 40*24*time.Hour, "alerts") // Expires instead, see RemoveExpiredTopicDelivery

		// Oldest first, up to the limit
		stale, err := store.StaleDeviceDelivery(context.Background(), now.Add(-30*24*time.Hour), 1)
		require.Nil(t, err)
		require.Len(t, stale, 1)
		require.Equal(t, older, stale[0].DeviceID)
		require.Equal(t, "fid1", stale[0].FID)
		require.Equal(t, device.PlatformIOS, stale[0].Platform)

		// Touched with a FID it no longer has: nothing happens; with its FID: no longer stale
		require.Nil(t, store.Touch(context.Background(), older, "other-fid", now))
		stale, err = store.StaleDeviceDelivery(context.Background(), now.Add(-30*24*time.Hour), 100)
		require.Nil(t, err)
		require.Len(t, stale, 2)
		require.Nil(t, store.Touch(context.Background(), older, "fid1", now))
		stale, err = store.StaleDeviceDelivery(context.Background(), now.Add(-30*24*time.Hour), 100)
		require.Nil(t, err)
		require.Len(t, stale, 1)
		require.Equal(t, old, stale[0].DeviceID)
	})
}

// createWithAge creates a device and sets its last registration to age ago
func createWithAge(t *testing.T, store *device.Store, d *db.DB, fid, delivery string, age time.Duration, topics ...string) string {
	t.Helper()
	dev := newTestDevice(fid, topics...)
	dev.Delivery = delivery
	id, _, err := store.Create(dev)
	require.Nil(t, err)
	_, err = d.Exec(fmt.Sprintf("UPDATE device SET updated_at = %d WHERE id = '%s'", time.Now().Add(-age).Unix(), id))
	require.Nil(t, err)
	return id
}

func TestStoreSavesReceivedCounts(t *testing.T) {
	forEachBackendWithDB(t, func(t *testing.T, store *device.Store, d *db.DB) {
		dev := newTestDevice("fid1", "news")
		dev.Received = &device.Received{Topic: 1, Device: 2}
		id := register(t, store, dev)
		require.Equal(t, device.Received{Topic: 1, Device: 2}, receivedCounts(t, d, id))

		// A registration replaces the counts: they are the app's sums over the last 24 hours
		dev.Received = &device.Received{Device: 7}
		register(t, store, dev)
		require.Equal(t, device.Received{Device: 7}, receivedCounts(t, d, id))
	})
}

func receivedCounts(t *testing.T, d *db.DB, id string) device.Received {
	t.Helper()
	var r device.Received
	row := d.QueryRow(`SELECT received_topic, received_device FROM device WHERE id = $1`, id)
	require.Nil(t, row.Scan(&r.Topic, &r.Device))
	return r
}
