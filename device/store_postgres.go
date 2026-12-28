package device

import (
	"heckel.io/ntfy/v2/db"
)

// Queries on the device tables, which are part of the user schema (see package user)
const (
	postgresSelectDeviceByIDQuery  = `SELECT id, fid FROM device WHERE id = $1`
	postgresSelectDeviceByFIDQuery = `SELECT id, fid FROM device WHERE fid = $1`
	postgresSelectDeviceCountQuery = `SELECT COUNT(*) FROM device`
	// One scan, grouped by everything the metrics need; the parameter is the cutoff for Active and New
	postgresSelectDeviceCountGroupsQuery = `
		SELECT platform, version, requested_delivery, delivery, updated_at >= $1, created_at >= $2,
			CASE
				WHEN received_topic < 0 THEN '` + ReceivedUnreported + `'
				WHEN received_topic > 0 AND received_device > 0 THEN '` + ReceivedBoth + `'
				WHEN received_topic > 0 THEN '` + ReceivedTopic + `'
				WHEN received_device > 0 THEN '` + ReceivedDevice + `'
				ELSE '` + ReceivedNone + `'
			END,
			COUNT(*)
		FROM device
		GROUP BY 1, 2, 3, 4, 5, 6, 7
	`
	// The delivery is inlined, not a parameter, so that generic plans can use the partial index idx_device_delivery_device
	postgresSelectTargetsForTopicQuery = `
		SELECT d.id, d.fid, d.platform, d.user_id, COALESCE(u.user_name, ''), COALESCE(u.role, ''), COALESCE(u.sync_topic, '')
		FROM device_topic t
		JOIN device d ON d.id = t.device_id
		LEFT JOIN "user" u ON u.id = d.user_id AND u.deleted IS NULL
		WHERE t.topic = $1 AND d.delivery = '` + DeliveryDevice + `'
	`
	// Lock the picked rows (FOR UPDATE), and skip the ones a registration holds; the WHERE is checked again on lock
	postgresSelectExpiredTopicDeliveryQuery = `
		SELECT id FROM device
		WHERE delivery = '` + DeliveryTopic + `' AND updated_at < $1
		ORDER BY updated_at
		LIMIT $2
		FOR UPDATE SKIP LOCKED
	`
	// The delivery is inlined, so that generic plans can use the partial index idx_device_device_delivery_updated_at
	postgresSelectStaleDeviceDeliveryQuery = `
		SELECT id, fid, platform FROM device
		WHERE delivery = '` + DeliveryDevice + `' AND updated_at < $1
		ORDER BY updated_at
		LIMIT $2
	`
	postgresTouchDeviceQuery  = `UPDATE device SET updated_at = $1, received_topic = -1, received_device = -1 WHERE id = $2 AND fid = $3`
	postgresInsertDeviceQuery = `
		INSERT INTO device (id, fid, platform, version, user_id, last_ip, requested_delivery, delivery, received_topic, received_device, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
	`
	postgresUpdateDeviceQuery = `
		UPDATE device
		SET fid = $1, platform = $2, version = $3, user_id = $4, last_ip = $5, delivery = $6, received_topic = $7, received_device = $8, updated_at = $9
		WHERE id = $10
		RETURNING requested_delivery
	`
	postgresDeleteDeviceQuery              = `DELETE FROM device WHERE id = $1`
	postgresDeleteDeviceWithFIDQuery       = `DELETE FROM device WHERE id = $1 AND fid = $2 RETURNING id`
	postgresDeleteOtherDevicesWithFIDQuery = `DELETE FROM device WHERE fid = $1 AND id <> $2 RETURNING id`
	postgresInsertDeviceTopicQuery         = `INSERT INTO device_topic (device_id, topic) VALUES ($1, $2)`
	postgresDeleteDeviceTopicAllQuery      = `DELETE FROM device_topic WHERE device_id = $1`
)

// NewPostgresStore creates a device store on the shared PostgreSQL pool, whose user schema holds the device tables
func NewPostgresStore(d *db.DB) *Store {
	return &Store{
		db: d,
		queries: queries{
			selectDeviceByID:           postgresSelectDeviceByIDQuery,
			selectDeviceByFID:          postgresSelectDeviceByFIDQuery,
			selectDeviceCount:          postgresSelectDeviceCountQuery,
			selectDeviceCountGroups:    postgresSelectDeviceCountGroupsQuery,
			selectTargetsForTopic:      postgresSelectTargetsForTopicQuery,
			selectExpiredTopicDelivery: postgresSelectExpiredTopicDeliveryQuery,
			selectStaleDeviceDelivery:  postgresSelectStaleDeviceDeliveryQuery,
			touchDevice:                postgresTouchDeviceQuery,
			insertDevice:               postgresInsertDeviceQuery,
			updateDevice:               postgresUpdateDeviceQuery,
			deleteDevice:               postgresDeleteDeviceQuery,
			deleteDeviceWithFID:        postgresDeleteDeviceWithFIDQuery,
			deleteOtherDevicesWithFID:  postgresDeleteOtherDevicesWithFIDQuery,
			insertDeviceTopic:          postgresInsertDeviceTopicQuery,
			deleteDeviceTopicAll:       postgresDeleteDeviceTopicAllQuery,
		},
	}
}
