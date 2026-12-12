package device_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	dbtest "heckel.io/ntfy/v2/db/test"
	"heckel.io/ntfy/v2/device"
	"heckel.io/ntfy/v2/user"
)

// forEachBackend runs f against a store on a user database, since the device tables are part of the user schema
func forEachBackend(t *testing.T, f func(t *testing.T, store *device.Store)) {
	t.Run("sqlite", func(t *testing.T) {
		d, err := user.OpenSQLite(filepath.Join(t.TempDir(), "user.db"))
		require.Nil(t, err)
		manager, err := user.NewSQLiteManager(d, "", &user.Config{}) // Creates the device tables
		require.Nil(t, err)
		t.Cleanup(func() { manager.Close() })
		f(t, device.NewSQLiteStore(d))
	})
	t.Run("postgres", func(t *testing.T) {
		d := dbtest.CreateTestPostgres(t)
		_, err := user.NewPostgresManager(d, &user.Config{}) // Creates the device tables
		require.Nil(t, err)
		f(t, device.NewPostgresStore(d))
	})
}

func newTestDevice(token string, topics ...string) *device.Device {
	d := &device.Device{
		FCMToken: token,
		Platform: device.PlatformIOS,
		Version:  "1.9.0",
		LastIP:   "1.2.3.0",
	}
	for _, t := range topics {
		d.Topics = append(d.Topics, &device.Topic{
			Topic:       t,
			MinPriority: 1,
		})
	}
	return d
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
		d.MutedUntil = 1
		d.Topics[1].MutedUntil = 1795900000
		d.Topics[1].MinPriority = 3
		id, err := store.Register(d)
		require.Nil(t, err)
		require.True(t, strings.HasPrefix(id, "d_"))
		require.Len(t, id, 26)

		targets, err := store.TargetsForTopic("news")
		require.Nil(t, err)
		require.Len(t, targets, 1)
		require.Equal(t, id, targets[0].DeviceID)
		require.Equal(t, "token1", targets[0].FCMToken)
		require.Equal(t, device.PlatformIOS, targets[0].Platform)
		require.Equal(t, "u_1234", targets[0].UserID)
		require.Equal(t, int64(1), targets[0].MutedUntil)
		require.Equal(t, int64(1795900000), targets[0].TopicMutedUntil)
		require.Equal(t, 3, targets[0].MinPriority)

		require.Equal(t, []string{"token1"}, targetTokens(t, store, "alerts"))
		require.Empty(t, targetTokens(t, store, "other"))
		count, err := store.Count()
		require.Nil(t, err)
		require.Equal(t, 1, count)
	})
}

func TestStoreRegisterUpdateReplacesTopicsAndToken(t *testing.T) {
	forEachBackend(t, func(t *testing.T, store *device.Store) {
		id, err := store.Register(newTestDevice("token1", "alerts", "news"))
		require.Nil(t, err)

		d := newTestDevice("token1b", "news", "backups")
		d.ID = id
		id2, err := store.Register(d)
		require.Nil(t, err)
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
		id, err := store.Register(newTestDevice("token1", "alerts"))
		require.Nil(t, err)
		id2, err := store.Register(newTestDevice("token1", "news"))
		require.Nil(t, err)
		require.Equal(t, id, id2)
		require.Empty(t, targetTokens(t, store, "alerts"))
		require.Equal(t, []string{"token1"}, targetTokens(t, store, "news"))
	})
}

func TestStoreRegisterUnknownIDCreatesNewRow(t *testing.T) {
	forEachBackend(t, func(t *testing.T, store *device.Store) {
		d := newTestDevice("token1", "alerts")
		d.ID = "d_unknownunknownunknownun"
		id, err := store.Register(d)
		require.Nil(t, err)
		require.NotEqual(t, d.ID, id)
		require.True(t, strings.HasPrefix(id, "d_"))
		require.Equal(t, []string{"token1"}, targetTokens(t, store, "alerts"))
	})
}

func TestStoreRegisterTokenMovesFromOtherRow(t *testing.T) {
	forEachBackend(t, func(t *testing.T, store *device.Store) {
		idA, err := store.Register(newTestDevice("tokenA", "alerts"))
		require.Nil(t, err)
		idB, err := store.Register(newTestDevice("tokenB", "news"))
		require.Nil(t, err)

		// Device A now has B's token: B's row goes, A keeps its ID
		d := newTestDevice("tokenB", "alerts")
		d.ID = idA
		id, err := store.Register(d)
		require.Nil(t, err)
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
		id, err := store.Register(newTestDevice("token1", "alerts"))
		require.Nil(t, err)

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

func TestStoreTargetsSkipFCMTopicsRows(t *testing.T) {
	forEachBackend(t, func(t *testing.T, store *device.Store) {
		_, err := store.Register(newTestDevice("token1", "alerts"))
		require.Nil(t, err)
		d := newTestDevice("token2", "alerts")
		d.FCMTopics = true
		_, err = store.Register(d)
		require.Nil(t, err)
		require.Equal(t, []string{"token1"}, targetTokens(t, store, "alerts"))
	})
}

func TestStoreRemove(t *testing.T) {
	forEachBackend(t, func(t *testing.T, store *device.Store) {
		id, err := store.Register(newTestDevice("token1", "alerts"))
		require.Nil(t, err)
		_, err = store.Register(newTestDevice("token2", "alerts"))
		require.Nil(t, err)

		require.Nil(t, store.Remove(id))
		require.Equal(t, []string{"token2"}, targetTokens(t, store, "alerts"))
		count, err := store.Count()
		require.Nil(t, err)
		require.Equal(t, 1, count)
	})
}

func TestStoreCountEmpty(t *testing.T) {
	forEachBackend(t, func(t *testing.T, store *device.Store) {
		count, err := store.Count()
		require.Nil(t, err)
		require.Equal(t, 0, count)
	})
}
