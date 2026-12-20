package device

import (
	_ "github.com/mattn/go-sqlite3" // SQLite driver
	"heckel.io/ntfy/v2/db"
)

// Queries on the device tables, which are part of the user schema (see package user)
const (
	sqliteSelectDeviceByIDQuery            = `SELECT id, fid FROM device WHERE id = ?`
	sqliteSelectDeviceByFIDQuery           = `SELECT id, fid FROM device WHERE fid = ?`
	sqliteSelectDeviceCountQuery           = `SELECT COUNT(*) FROM device`
	sqliteSelectDeviceCountByDeliveryQuery = `
		SELECT platform, requested_delivery, delivery, COUNT(*)
		FROM device
		GROUP BY platform, requested_delivery, delivery
	`
	sqliteSelectTargetsForTopicQuery = `
		SELECT d.id, d.fid, d.platform, d.user_id, COALESCE(u.user, ''), COALESCE(u.role, ''), COALESCE(u.sync_topic, '')
		FROM device_topic t
		JOIN device d ON d.id = t.device_id
		LEFT JOIN user u ON u.id = d.user_id AND u.deleted IS NULL
		WHERE t.topic = ? AND d.delivery = ?
	`
	sqliteInsertDeviceQuery = `
		INSERT INTO device (id, fid, platform, version, user_id, last_ip, requested_delivery, delivery, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`
	sqliteUpdateDeviceQuery = `
		UPDATE device
		SET fid = ?, platform = ?, version = ?, user_id = ?, last_ip = ?, delivery = ?, updated_at = ?
		WHERE id = ?
		RETURNING requested_delivery
	`
	sqliteDeleteDeviceQuery              = `DELETE FROM device WHERE id = ?`
	sqliteDeleteDeviceWithFIDQuery       = `DELETE FROM device WHERE id = ? AND fid = ? RETURNING id`
	sqliteDeleteOtherDevicesWithFIDQuery = `DELETE FROM device WHERE fid = ? AND id <> ? RETURNING id`
	sqliteInsertDeviceTopicQuery         = `INSERT INTO device_topic (device_id, topic) VALUES (?, ?)`
	sqliteDeleteDeviceTopicAllQuery      = `DELETE FROM device_topic WHERE device_id = ?`
)

// NewSQLiteStore creates a device store on the SQLite user database (auth-file), which holds the device tables
func NewSQLiteStore(d *db.DB) *Store {
	return &Store{
		db: d,
		queries: queries{
			selectDeviceByID:            sqliteSelectDeviceByIDQuery,
			selectDeviceByFID:           sqliteSelectDeviceByFIDQuery,
			selectDeviceCount:           sqliteSelectDeviceCountQuery,
			selectDeviceCountByDelivery: sqliteSelectDeviceCountByDeliveryQuery,
			selectTargetsForTopic:       sqliteSelectTargetsForTopicQuery,
			insertDevice:                sqliteInsertDeviceQuery,
			updateDevice:                sqliteUpdateDeviceQuery,
			deleteDevice:                sqliteDeleteDeviceQuery,
			deleteDeviceWithFID:         sqliteDeleteDeviceWithFIDQuery,
			deleteOtherDevicesWithFID:   sqliteDeleteOtherDevicesWithFIDQuery,
			insertDeviceTopic:           sqliteInsertDeviceTopicQuery,
			deleteDeviceTopicAll:        sqliteDeleteDeviceTopicAllQuery,
		},
	}
}
