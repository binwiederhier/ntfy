package device

import (
	"database/sql"

	_ "github.com/mattn/go-sqlite3" // SQLite driver
	"heckel.io/ntfy/v2/db"
	"heckel.io/ntfy/v2/db/schema"
)

const (
	sqliteBuiltinStartupQueries = `
		PRAGMA foreign_keys = ON;
	`

	sqliteSelectDeviceIDByIDQuery       = `SELECT id FROM device WHERE id = ?`
	sqliteSelectDeviceIDByFCMTokenQuery = `SELECT id FROM device WHERE fcm_token = ?`
	sqliteSelectDeviceCountQuery        = `SELECT COUNT(*) FROM device`
	sqliteSelectTargetsForTopicQuery    = `
		SELECT d.id, d.fcm_token, d.platform, d.user_id, d.muted_until, t.muted_until, t.min_priority
		FROM device_topic t
		JOIN device d ON d.id = t.device_id
		WHERE t.topic = ? AND NOT d.fcm_topics
	`
	sqliteInsertDeviceQuery = `
		INSERT INTO device (id, fcm_token, platform, version, user_id, user_token, last_ip, muted_until, fcm_topics, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`
	sqliteUpdateDeviceQuery = `
		UPDATE device
		SET fcm_token = ?, platform = ?, version = ?, user_id = ?, user_token = ?, last_ip = ?, muted_until = ?, fcm_topics = ?, updated_at = ?
		WHERE id = ?
	`
	sqliteDeleteDeviceQuery           = `DELETE FROM device WHERE id = ?`
	sqliteDeleteDeviceByFCMTokenQuery = `DELETE FROM device WHERE fcm_token = ? AND id <> ?`
	sqliteInsertDeviceTopicQuery      = `INSERT INTO device_topic (device_id, topic, muted_until, min_priority) VALUES (?, ?, ?, ?)`
	sqliteDeleteDeviceTopicAllQuery   = `DELETE FROM device_topic WHERE device_id = ?`
)

// Schema
var (
	sqliteCreateTables = schema.AsMigrateFunc(`
		CREATE TABLE IF NOT EXISTS device (
			id TEXT PRIMARY KEY,
			fcm_token TEXT NOT NULL,
			platform TEXT NOT NULL,
			version TEXT NOT NULL,
			user_id TEXT NOT NULL DEFAULT '',
			user_token TEXT NOT NULL DEFAULT '',
			last_ip TEXT NOT NULL,
			muted_until INT NOT NULL DEFAULT 0,
			fcm_topics INT NOT NULL DEFAULT 0,
			created_at INT NOT NULL,
			updated_at INT NOT NULL
		);
		CREATE UNIQUE INDEX IF NOT EXISTS idx_device_fcm_token ON device (fcm_token);
		CREATE INDEX IF NOT EXISTS idx_device_user_id ON device (user_id);
		CREATE INDEX IF NOT EXISTS idx_device_user_token ON device (user_token);
		CREATE INDEX IF NOT EXISTS idx_device_updated_at ON device (updated_at);
		CREATE TABLE IF NOT EXISTS device_topic (
			device_id TEXT NOT NULL,
			topic TEXT NOT NULL,
			muted_until INT NOT NULL DEFAULT 0,
			min_priority INT NOT NULL DEFAULT 1,
			PRIMARY KEY (device_id, topic),
			FOREIGN KEY (device_id) REFERENCES device (id) ON DELETE CASCADE
		);
		CREATE INDEX IF NOT EXISTS idx_device_topic_topic ON device_topic (topic);
	`)
)

// NewSQLiteStore creates a new SQLite-backed device store.
func NewSQLiteStore(filename, startupQueries string) (*Store, error) {
	d, err := sql.Open("sqlite3", filename)
	if err != nil {
		return nil, err
	}
	if err := schema.Migrate(d, schema.SQLite, schemaStore, sqliteCreateTables, nil); err != nil {
		return nil, err
	}
	if err := runSQLiteStartupQueries(d, startupQueries); err != nil {
		return nil, err
	}
	return &Store{
		db: db.New(&db.Host{DB: d}, nil),
		queries: queries{
			selectDeviceIDByID:       sqliteSelectDeviceIDByIDQuery,
			selectDeviceIDByFCMToken: sqliteSelectDeviceIDByFCMTokenQuery,
			selectDeviceCount:        sqliteSelectDeviceCountQuery,
			selectTargetsForTopic:    sqliteSelectTargetsForTopicQuery,
			insertDevice:             sqliteInsertDeviceQuery,
			updateDevice:             sqliteUpdateDeviceQuery,
			deleteDevice:             sqliteDeleteDeviceQuery,
			deleteDeviceByFCMToken:   sqliteDeleteDeviceByFCMTokenQuery,
			insertDeviceTopic:        sqliteInsertDeviceTopicQuery,
			deleteDeviceTopicAll:     sqliteDeleteDeviceTopicAllQuery,
		},
	}, nil
}

func runSQLiteStartupQueries(db *sql.DB, startupQueries string) error {
	if _, err := db.Exec(startupQueries); err != nil {
		return err
	}
	if _, err := db.Exec(sqliteBuiltinStartupQueries); err != nil {
		return err
	}
	return nil
}
