package main

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// Use SQLite for both ends so we can exercise the import without a server.
func testDB(t *testing.T, path, schema string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", path)
	require.NoError(t, err)
	t.Cleanup(func() { db.Close() })
	_, err = db.Exec(schema)
	require.NoError(t, err)
	return db
}

func TestImportUserPhonesReadError(t *testing.T) {
	src := testDB(t, ":memory:", `
		CREATE TABLE user (id TEXT PRIMARY KEY);
		INSERT INTO user VALUES ('a');
		CREATE VIEW user_phone AS
			SELECT 'a' AS user_id, '123' AS phone_number
			UNION ALL SELECT 'a', abs(-9223372036854775808);
	`)
	dst := testDB(t, ":memory:", `
		CREATE TABLE user_phone (user_id TEXT, phone_number TEXT, PRIMARY KEY (user_id, phone_number));
	`)
	_, err := importUserPhones(src, dst)
	require.ErrorContains(t, err, "integer overflow")
	var count int
	require.NoError(t, dst.QueryRow("SELECT COUNT(*) FROM user_phone").Scan(&count))
	require.Zero(t, count)
}

func TestImportWebPushTopicReadError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "webpush.db")
	testDB(t, path, `
		CREATE VIEW subscription AS SELECT 'a' AS id, '' AS endpoint, '' AS key_auth,
			'' AS key_p256dh, '' AS user_id, '' AS subscriber_ip, 0 AS updated_at, 0 AS warned_at;
		CREATE VIEW subscription_topic AS SELECT 'a' AS subscription_id, 'news' AS topic
			UNION ALL SELECT 'a', abs(-9223372036854775808);
	`)
	dst := testDB(t, ":memory:", createWebPushSchemaQuery)
	require.ErrorContains(t, importWebPush(path, dst), "integer overflow")
	var count int
	require.NoError(t, dst.QueryRow("SELECT COUNT(*) FROM webpush_subscription_topic").Scan(&count))
	require.Zero(t, count)
}

func TestImportMessagesBatches(t *testing.T) {
	for _, tc := range []struct {
		name    string
		rows    int
		last    any
		want    int
		wantErr string
	}{
		{"empty", 0, 1, 0, ""},
		{"full batch", batchSize, 1, batchSize, ""},
		{"partial second batch", batchSize + 1, 1, batchSize + 1, ""},
		{"scan error", batchSize + 1, nil, batchSize, "scanning message"},
		{"read error", batchSize + 2, int64(-1 << 63), batchSize, "integer overflow"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "cache.db")
			src := testDB(t, path, `
				CREATE TABLE data (n INTEGER PRIMARY KEY, value INTEGER);
				CREATE VIEW messages AS SELECT
					n AS mid, '' AS sequence_id, n AS time, '' AS event, 0 AS expires,
					't' AS topic, abs(value) AS message, '' AS title, 0 AS priority,
					'' AS tags, '' AS click, '' AS icon, '' AS actions, '' AS attachment_name,
					'' AS attachment_type, 0 AS attachment_size, 0 AS attachment_expires,
					'' AS attachment_url, 0 AS attachment_deleted, '' AS sender, '' AS user,
					'' AS content_type, '' AS encoding, 1 AS published FROM data;
			`)
			_, err := src.Exec(`
				WITH RECURSIVE seq(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM seq WHERE n < ?1)
				INSERT INTO data SELECT n, CASE WHEN n = ?1 THEN ?2 ELSE 1 END FROM seq WHERE n <= ?1
			`, tc.rows, tc.last)
			require.NoError(t, err)
			dst := testDB(t, ":memory:", createMessageSchemaQuery)
			err = importMessages(path, dst, 0)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
			} else {
				require.NoError(t, err)
			}
			require.Zero(t, dst.Stats().InUse)
			var count int
			require.NoError(t, dst.QueryRow("SELECT COUNT(*) FROM message").Scan(&count))
			require.Equal(t, tc.want, count)
		})
	}
}

func TestVerifyContentReadError(t *testing.T) {
	src := testDB(t, ":memory:", "")
	dst := testDB(t, ":memory:", "")
	const good = "SELECT 1"
	const bad = "SELECT 1 UNION ALL SELECT abs(-9223372036854775808)"
	for _, tc := range []struct {
		src, dst   string
		wantFailed bool
	}{
		{good, good, false},
		{bad, good, true},
		{good, bad, true},
	} {
		t.Run(tc.src+" vs "+tc.dst, func(t *testing.T) {
			failed := false
			verifyContent(src, dst, "test", tc.src, tc.dst, &failed)
			require.Equal(t, tc.wantFailed, failed)
		})
	}
}

func TestVerifySampledMessagesReadError(t *testing.T) {
	src := testDB(t, ":memory:", `
		CREATE TABLE data (mid INTEGER PRIMARY KEY, value INTEGER);
		INSERT INTO data VALUES (1, 1), (2, -9223372036854775808);
		CREATE VIEW messages AS SELECT mid, 't' AS topic, 0 AS time, abs(value) AS message,
			'' AS title, '' AS tags, 0 AS priority FROM data;
	`)
	dst := testDB(t, ":memory:", `
		CREATE VIEW message AS SELECT '1' AS mid, 't' AS topic, 0 AS time, '1' AS message,
			'' AS title, '' AS tags, 0 AS priority;
	`)
	failed := false
	verifySampledMessages(src, dst, &failed)
	require.True(t, failed)
}
