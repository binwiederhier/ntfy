package device

import (
	_ "github.com/mattn/go-sqlite3" // SQLite driver
	"heckel.io/ntfy/v2/db"
)

// Queries on the device tables, which are part of the user schema (see package user)
const (
	sqliteSelectDeviceByIDQuery      = `SELECT id, fid FROM device WHERE id = ?`
	sqliteSelectDeviceByFIDQuery     = `SELECT id, fid FROM device WHERE fid = ?`
	sqliteSelectDeviceCountQuery     = `SELECT COUNT(*) FROM device`
	sqliteSelectTargetsForTopicQuery = `
		SELECT d.id, d.fid, d.platform, d.user_id, COALESCE(u.user, ''), COALESCE(u.role, ''), COALESCE(u.sync_topic, ''), COALESCE(u.terms_accepted, 0)
		FROM device_topic t
		JOIN device d ON d.id = t.device_id
		LEFT JOIN user u ON u.id = d.user_id AND u.deleted IS NULL
		WHERE t.topic = ? AND d.delivery = '` + DeliveryDevice + `'
	`
	// No row locks: a write transaction locks the whole database
	sqliteSelectExpiredTopicDeliveryQuery = `
		SELECT id FROM device
		WHERE delivery = '` + DeliveryTopic + `' AND updated_at < ?
		ORDER BY updated_at
		LIMIT ?
	`
	// The delivery is inlined, so that generic plans can use the partial index idx_device_device_delivery_updated_at
	sqliteSelectStaleDeviceDeliveryQuery = `
		SELECT id, fid, platform FROM device
		WHERE delivery = '` + DeliveryDevice + `' AND updated_at < ?
		ORDER BY updated_at
		LIMIT ?
	`
	sqliteTouchDeviceQuery  = `UPDATE device SET updated_at = ? WHERE id = ? AND fid = ?`
	sqliteInsertDeviceQuery = `
		INSERT INTO device (id, fid, platform, version, user_id, last_ip, requested_delivery, delivery, received_topic, received_device, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`
	sqliteUpdateDeviceQuery = `
		UPDATE device
		SET fid = ?, platform = ?, version = ?, user_id = ?, last_ip = ?, delivery = ?, received_topic = ?, received_device = ?, updated_at = ?
		WHERE id = ?
		RETURNING requested_delivery
	`
	sqliteDeleteDeviceQuery              = `DELETE FROM device WHERE id = ?`
	sqliteDeleteDeviceWithFIDQuery       = `DELETE FROM device WHERE id = ? AND fid = ? RETURNING id`
	sqliteDeleteOtherDevicesWithFIDQuery = `DELETE FROM device WHERE fid = ? AND id <> ? RETURNING id`
	sqliteSelectDeviceTopicsQuery        = `SELECT topic FROM device_topic WHERE device_id = ?`
	sqliteInsertDeviceTopicQuery         = `INSERT INTO device_topic (device_id, topic) VALUES (?, ?)`
	sqliteDeleteDeviceTopicQuery         = `DELETE FROM device_topic WHERE device_id = ? AND topic = ?`
	sqliteDeleteDeviceTopicAllQuery      = `DELETE FROM device_topic WHERE device_id = ?`
	// The IDs are a JSON array, so that any number of them is one statement
	sqliteDeleteDevicesQuery       = `DELETE FROM device WHERE id IN (SELECT value FROM json_each(?))`
	sqliteDeleteDevicesTopicsQuery = `DELETE FROM device_topic WHERE device_id IN (SELECT value FROM json_each(?))`
)

// NewSQLiteStore creates a device store on the SQLite user database (auth-file), which holds the device tables
func NewSQLiteStore(d *db.DB) *Store {
	return &Store{
		db: d,
		queries: queries{
			selectDeviceByID:           sqliteSelectDeviceByIDQuery,
			selectDeviceByFID:          sqliteSelectDeviceByFIDQuery,
			selectDeviceCount:          sqliteSelectDeviceCountQuery,
			selectTargetsForTopic:      sqliteSelectTargetsForTopicQuery,
			selectExpiredTopicDelivery: sqliteSelectExpiredTopicDeliveryQuery,
			selectStaleDeviceDelivery:  sqliteSelectStaleDeviceDeliveryQuery,
			touchDevice:                sqliteTouchDeviceQuery,
			insertDevice:               sqliteInsertDeviceQuery,
			updateDevice:               sqliteUpdateDeviceQuery,
			deleteDevice:               sqliteDeleteDeviceQuery,
			deleteDeviceWithFID:        sqliteDeleteDeviceWithFIDQuery,
			deleteOtherDevicesWithFID:  sqliteDeleteOtherDevicesWithFIDQuery,
			selectDeviceTopics:         sqliteSelectDeviceTopicsQuery,
			insertDeviceTopic:          sqliteInsertDeviceTopicQuery,
			deleteDeviceTopic:          sqliteDeleteDeviceTopicQuery,
			deleteDeviceTopicAll:       sqliteDeleteDeviceTopicAllQuery,
			deleteDevices:              sqliteDeleteDevicesQuery,
			deleteDevicesTopics:        sqliteDeleteDevicesTopicsQuery,
		},
	}
}
