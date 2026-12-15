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
		SELECT d.id, d.fcm_token, d.platform, d.user_id
		FROM device_topic t
		JOIN device d ON d.id = t.device_id
		WHERE t.topic = ? AND d.fcm_delivery_client = ?
	`
	sqliteInsertDeviceQuery = `
		INSERT INTO device (id, fcm_token, platform, version, user_id, last_ip, fcm_delivery_server, fcm_delivery_client, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`
	sqliteUpdateDeviceQuery = `
		UPDATE device
		SET fcm_token = ?, platform = ?, version = ?, user_id = ?, last_ip = ?, fcm_delivery_client = ?, updated_at = ?
		WHERE id = ?
		RETURNING fcm_delivery_server
	`
	sqliteDeleteDeviceQuery                = `DELETE FROM device WHERE id = ?`
	sqliteDeleteDeviceWithTokenQuery       = `DELETE FROM device WHERE id = ? AND fcm_token = ?`
	sqliteDeleteDeviceByFCMTokenQuery      = `DELETE FROM device WHERE fcm_token = ? AND id <> ?`
	sqliteInsertDeviceTopicQuery           = `INSERT INTO device_topic (device_id, topic) VALUES (?, ?)`
	sqliteDeleteDeviceTopicAllQuery        = `DELETE FROM device_topic WHERE device_id = ?`
	sqliteDeleteDeviceTopicByFCMTokenQuery = `DELETE FROM device_topic WHERE device_id IN (SELECT id FROM device WHERE fcm_token = ? AND id <> ?)`
	sqliteDeleteDeviceTopicWithTokenQuery  = `DELETE FROM device_topic WHERE device_id IN (SELECT id FROM device WHERE id = ? AND fcm_token = ?)`
)

// NewSQLiteStore creates a device store on the SQLite user database (auth-file), which holds the device tables
func NewSQLiteStore(d *db.DB) *Store {
	return &Store{
		db: d,
		queries: queries{
			selectDeviceIDByID:          sqliteSelectDeviceIDByIDQuery,
			selectDeviceIDByFCMToken:    sqliteSelectDeviceIDByFCMTokenQuery,
			selectDeviceCount:           sqliteSelectDeviceCountQuery,
			selectTargetsForTopic:       sqliteSelectTargetsForTopicQuery,
			insertDevice:                sqliteInsertDeviceQuery,
			updateDevice:                sqliteUpdateDeviceQuery,
			deleteDevice:                sqliteDeleteDeviceQuery,
			deleteDeviceWithToken:       sqliteDeleteDeviceWithTokenQuery,
			deleteDeviceByFCMToken:      sqliteDeleteDeviceByFCMTokenQuery,
			insertDeviceTopic:           sqliteInsertDeviceTopicQuery,
			deleteDeviceTopicAll:        sqliteDeleteDeviceTopicAllQuery,
			deleteDeviceTopicByFCMToken: sqliteDeleteDeviceTopicByFCMTokenQuery,
			deleteDeviceTopicWithToken:  sqliteDeleteDeviceTopicWithTokenQuery,
		},
	}
}
