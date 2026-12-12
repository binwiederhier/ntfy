package device

import (
	_ "github.com/mattn/go-sqlite3" // SQLite driver
	"heckel.io/ntfy/v2/db"
)

// Queries on the device tables, which are part of the user schema (see package user)
const (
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

// NewSQLiteStore creates a device store on the SQLite user database (auth-file), which holds the device tables
func NewSQLiteStore(d *db.DB) *Store {
	return &Store{
		db: d,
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
	}
}
