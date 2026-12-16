package device_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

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
	t.Run("sqlite", func(t *testing.T) {
		d, err := user.OpenSQLite(filepath.Join(t.TempDir(), "user.db"))
		require.Nil(t, err)
		manager, err := user.NewSQLiteManager(d, "", &user.Config{}) // Creates the device tables
		require.Nil(t, err)
		t.Cleanup(func() { manager.Close() })
		f(t, device.NewSQLiteStore(d), d)
	})
	t.Run("postgres", func(t *testing.T) {
		d := dbtest.CreateTestPostgres(t)
		_, err := user.NewPostgresManager(d, &user.Config{}) // Creates the device tables
		require.Nil(t, err)
		f(t, device.NewPostgresStore(d), d)
	})
}

func newTestDevice(token string, topics ...string) *device.Device {
	return &device.Device{
		FCMToken:          token,
		Platform:          device.PlatformIOS,
		Version:           "1.9.0",
		LastIP:            "1.2.3.0",
		RequestedDelivery: device.DeliveryToken,
		Delivery:          device.DeliveryToken,
		Topics:            topics,
	}
}

func register(t *testing.T, store *device.Store, d *device.Device) string {
	t.Helper()
	id, _, err := store.Register(d)
	require.Nil(t, err)
	return id
}

func targetTokens(t *testing.T, store *device.Store, topic string) []string {
	t.Helper()
	targets, err := store.TargetsForTopic(topic)
	require.Nil(t, err)
	tokens := make([]string, 0, len(targets))
	for _, target := range targets {
		tokens = append(tokens, target.FCMToken)
	}
	return tokens
}

func TestStoreRegisterNewDevice(t *testing.T) {
	forEachBackend(t, func(t *testing.T, store *device.Store) {
		d := newTestDevice("token1", "alerts", "news")
		d.UserID = "u_1234"
		id, requestedDelivery, err := store.Register(d)
		require.Nil(t, err)
		require.Equal(t, device.DeliveryToken, requestedDelivery)
		require.True(t, strings.HasPrefix(id, "d_"))
		require.Len(t, id, 26)

		targets, err := store.TargetsForTopic("news")
		require.Nil(t, err)
		require.Len(t, targets, 1)
		require.Equal(t, id, targets[0].DeviceID)
		require.Equal(t, "token1", targets[0].FCMToken)
		require.Equal(t, device.PlatformIOS, targets[0].Platform)
		require.Equal(t, "u_1234", targets[0].UserID)

		require.Equal(t, []string{"token1"}, targetTokens(t, store, "alerts"))
		require.Empty(t, targetTokens(t, store, "other"))
		count, err := store.Count()
		require.Nil(t, err)
		require.Equal(t, 1, count)
	})
}

func TestStoreRegisterUpdateReplacesTopicsAndToken(t *testing.T) {
	forEachBackend(t, func(t *testing.T, store *device.Store) {
		id := register(t, store, newTestDevice("token1", "alerts", "news"))

		d := newTestDevice("token1b", "news", "backups")
		d.ID = id
		id2 := register(t, store, d)
		require.Equal(t, id, id2)

		require.Empty(t, targetTokens(t, store, "alerts"))
		require.Equal(t, []string{"token1b"}, targetTokens(t, store, "news"))
		require.Equal(t, []string{"token1b"}, targetTokens(t, store, "backups"))
		count, err := store.Count()
		require.Nil(t, err)
		require.Equal(t, 1, count)
	})
}

func TestStoreRegisterWithoutIDReusesTokenRow(t *testing.T) {
	forEachBackend(t, func(t *testing.T, store *device.Store) {
		id := register(t, store, newTestDevice("token1", "alerts"))
		id2 := register(t, store, newTestDevice("token1", "news"))
		require.Equal(t, id, id2)
		require.Empty(t, targetTokens(t, store, "alerts"))
		require.Equal(t, []string{"token1"}, targetTokens(t, store, "news"))
	})
}

func TestStoreRegisterUnknownIDCreatesNewRow(t *testing.T) {
	forEachBackend(t, func(t *testing.T, store *device.Store) {
		d := newTestDevice("token1", "alerts")
		d.ID = "d_unknownunknownunknownun"
		id := register(t, store, d)
		require.NotEqual(t, d.ID, id)
		require.True(t, strings.HasPrefix(id, "d_"))
		require.Equal(t, []string{"token1"}, targetTokens(t, store, "alerts"))
	})
}

func TestStoreRegisterTokenMovesFromOtherRow(t *testing.T) {
	forEachBackend(t, func(t *testing.T, store *device.Store) {
		idA := register(t, store, newTestDevice("tokenA", "alerts"))
		idB := register(t, store, newTestDevice("tokenB", "news"))

		// Device A now has B's token: B's row goes, A keeps its ID
		d := newTestDevice("tokenB", "alerts")
		d.ID = idA
		id := register(t, store, d)
		require.Equal(t, idA, id)

		require.Empty(t, targetTokens(t, store, "news"))
		require.Equal(t, []string{"tokenB"}, targetTokens(t, store, "alerts"))
		existing, err := store.Lookup(idB, "")
		require.Nil(t, err)
		require.Equal(t, "", existing)
		count, err := store.Count()
		require.Nil(t, err)
		require.Equal(t, 1, count)
	})
}

func TestStoreLookup(t *testing.T) {
	forEachBackend(t, func(t *testing.T, store *device.Store) {
		id := register(t, store, newTestDevice("token1", "alerts"))

		existing, err := store.Lookup(id, "other")
		require.Nil(t, err)
		require.Equal(t, id, existing)

		existing, err = store.Lookup("", "token1")
		require.Nil(t, err)
		require.Equal(t, id, existing)

		existing, err = store.Lookup("d_unknownunknownunknownun", "token1")
		require.Nil(t, err)
		require.Equal(t, id, existing)

		existing, err = store.Lookup("", "token2")
		require.Nil(t, err)
		require.Equal(t, "", existing)
	})
}

func TestStoreTargetsFollowClientDelivery(t *testing.T) {
	forEachBackend(t, func(t *testing.T, store *device.Store) {
		// Sends follow what the app does, not what the server wants
		register(t, store, newTestDevice("token1", "alerts"))
		d := newTestDevice("token2", "alerts")
		d.Delivery = device.DeliveryTopic
		register(t, store, d)
		d = newTestDevice("token3", "alerts")
		d.RequestedDelivery = device.DeliveryTopic
		register(t, store, d)
		require.ElementsMatch(t, []string{"token1", "token3"}, targetTokens(t, store, "alerts"))
	})
}

func TestStoreRegisterKeepsServerDelivery(t *testing.T) {
	forEachBackend(t, func(t *testing.T, store *device.Store) {
		// The default only applies to a new row: a registration never overwrites what the server wants
		d := newTestDevice("token1", "alerts")
		d.RequestedDelivery = device.DeliveryTopic
		d.Delivery = device.DeliveryTopic
		id, requestedDelivery, err := store.Register(d)
		require.Nil(t, err)
		require.Equal(t, device.DeliveryTopic, requestedDelivery)

		d = newTestDevice("token1", "alerts")
		d.ID = id
		d.RequestedDelivery = device.DeliveryToken
		d.Delivery = device.DeliveryTopic
		_, requestedDelivery, err = store.Register(d)
		require.Nil(t, err)
		require.Equal(t, device.DeliveryTopic, requestedDelivery)
		require.Empty(t, targetTokens(t, store, "alerts"))

		// The app reports token: sends follow the client, the server value stays
		d.Delivery = device.DeliveryToken
		_, requestedDelivery, err = store.Register(d)
		require.Nil(t, err)
		require.Equal(t, device.DeliveryTopic, requestedDelivery)
		require.Equal(t, []string{"token1"}, targetTokens(t, store, "alerts"))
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
		idA := register(t, store, newTestDevice("tokenA", "alerts"))
		idB := register(t, store, newTestDevice("tokenB", "alerts"))
		register(t, store, newTestDevice("tokenC", "alerts"))
		idD := register(t, store, newTestDevice("tokenD", "news"))
		require.Nil(t, store.Remove(idA))
		require.Nil(t, store.RemoveWithToken(idB, "tokenB"))
		moved := newTestDevice("tokenC", "news") // D now has C's token: C's row goes
		moved.ID = idD
		register(t, store, moved)

		var topics int
		require.Nil(t, d.QueryRow("SELECT COUNT(*) FROM device_topic").Scan(&topics))
		require.Equal(t, 1, topics)
	})
}

func TestStoreRemove(t *testing.T) {
	forEachBackend(t, func(t *testing.T, store *device.Store) {
		id := register(t, store, newTestDevice("token1", "alerts"))
		register(t, store, newTestDevice("token2", "alerts"))

		require.Nil(t, store.Remove(id))
		require.Equal(t, []string{"token2"}, targetTokens(t, store, "alerts"))
		count, err := store.Count()
		require.Nil(t, err)
		require.Equal(t, 1, count)
	})
}

func TestStoreRemoveWithToken(t *testing.T) {
	forEachBackend(t, func(t *testing.T, store *device.Store) {
		id := register(t, store, newTestDevice("token1", "alerts"))

		// The device got a new token since the send: the row stays
		d := newTestDevice("token2", "alerts")
		d.ID = id
		register(t, store, d)
		require.Nil(t, store.RemoveWithToken(id, "token1"))
		require.Equal(t, []string{"token2"}, targetTokens(t, store, "alerts"))

		// The token is still the device's: the row goes
		require.Nil(t, store.RemoveWithToken(id, "token2"))
		require.Empty(t, targetTokens(t, store, "alerts"))
		count, err := store.Count()
		require.Nil(t, err)
		require.Equal(t, 0, count)
	})
}

func TestStoreCountEmpty(t *testing.T) {
	forEachBackend(t, func(t *testing.T, store *device.Store) {
		count, err := store.Count()
		require.Nil(t, err)
		require.Equal(t, 0, count)
	})
}
