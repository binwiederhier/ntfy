package message

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
	"heckel.io/ntfy/v2/db"
)

func init() {
	sql.Register("sqlite3_with_current_schema", &sqlite3.SQLiteDriver{
		ConnectHook: func(conn *sqlite3.SQLiteConn) error {
			return conn.RegisterFunc("current_schema", func() string { return "public" }, true)
		},
	})
}

// A lagging replica does not yet know about idx_message_topic_published_id, created by migration 16->17
// on the primary. The schema check must ask the primary, or Topics() falls back to the slow grouping query.
func TestCache_Topics_ChecksIndexOnPrimary(t *testing.T) {
	primary, err := sql.Open("sqlite3_with_current_schema", filepath.Join(t.TempDir(), "primary.db"))
	require.Nil(t, err)
	replica, err := sql.Open("sqlite3_with_current_schema", filepath.Join(t.TempDir(), "replica.db"))
	require.Nil(t, err)
	d := db.New(&db.Host{DB: primary}, []*db.Host{{DB: replica}})
	defer d.Close()
	d.MarkReplicasHealthyForTest()

	// Minimal schema on the primary only; the replica's message table is empty (no index created on it).
	for _, query := range []string{
		`CREATE TABLE message (topic TEXT, published BOOLEAN)`,
		`CREATE TABLE pg_indexes (schemaname TEXT, tablename TEXT, indexname TEXT)`,
		`INSERT INTO pg_indexes VALUES ('public', 'message', 'idx_message_topic_published_id')`,
	} {
		_, err = primary.Exec(query)
		require.Nil(t, err)
	}
	_, err = replica.Exec(`CREATE TABLE message (topic TEXT, published BOOLEAN)`)
	require.Nil(t, err)

	c := &Cache{db: d, queries: queries{selectTopics: "SELECT topic FROM message GROUP BY topic"}, postgres: true}
	topics, err := c.Topics()
	require.Nil(t, err)
	require.Empty(t, topics)
}
