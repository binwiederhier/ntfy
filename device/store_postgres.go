package device

import (
	"heckel.io/ntfy/v2/db"
)

// Queries on the device tables, which are part of the user schema (see package user)
const (
	postgresSelectDeviceIDByIDQuery       = `SELECT id FROM device WHERE id = $1`
	postgresSelectDeviceIDByFCMTokenQuery = `SELECT id FROM device WHERE fcm_token = $1`
	postgresSelectDeviceCountQuery        = `SELECT COUNT(*) FROM device`
	postgresSelectTargetsForTopicQuery    = `
		SELECT d.id, d.fcm_token, d.platform, d.user_id
		FROM device_topic t
		JOIN device d ON d.id = t.device_id
		WHERE t.topic = $1 AND d.fcm_delivery_client = $2
	`
	postgresInsertDeviceQuery = `
		INSERT INTO device (id, fcm_token, platform, version, user_id, last_ip, fcm_delivery_server, fcm_delivery_client, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
	`
	postgresUpdateDeviceQuery = `
		UPDATE device
		SET fcm_token = $1, platform = $2, version = $3, user_id = $4, last_ip = $5, fcm_delivery_client = $6, updated_at = $7
		WHERE id = $8
		RETURNING fcm_delivery_server
	`
	postgresDeleteDeviceQuery                = `DELETE FROM device WHERE id = $1`
	postgresDeleteDeviceWithTokenQuery       = `DELETE FROM device WHERE id = $1 AND fcm_token = $2`
	postgresDeleteDeviceByFCMTokenQuery      = `DELETE FROM device WHERE fcm_token = $1 AND id <> $2`
	postgresInsertDeviceTopicQuery           = `INSERT INTO device_topic (device_id, topic) VALUES ($1, $2)`
	postgresDeleteDeviceTopicAllQuery        = `DELETE FROM device_topic WHERE device_id = $1`
	postgresDeleteDeviceTopicByFCMTokenQuery = `DELETE FROM device_topic WHERE device_id IN (SELECT id FROM device WHERE fcm_token = $1 AND id <> $2)`
	postgresDeleteDeviceTopicWithTokenQuery  = `DELETE FROM device_topic WHERE device_id IN (SELECT id FROM device WHERE id = $1 AND fcm_token = $2)`
)

// NewPostgresStore creates a device store on the shared PostgreSQL pool, whose user schema holds the device tables
func NewPostgresStore(d *db.DB) *Store {
	return &Store{
		db: d,
		queries: queries{
			selectDeviceIDByID:          postgresSelectDeviceIDByIDQuery,
			selectDeviceIDByFCMToken:    postgresSelectDeviceIDByFCMTokenQuery,
			selectDeviceCount:           postgresSelectDeviceCountQuery,
			selectTargetsForTopic:       postgresSelectTargetsForTopicQuery,
			insertDevice:                postgresInsertDeviceQuery,
			updateDevice:                postgresUpdateDeviceQuery,
			deleteDevice:                postgresDeleteDeviceQuery,
			deleteDeviceWithToken:       postgresDeleteDeviceWithTokenQuery,
			deleteDeviceByFCMToken:      postgresDeleteDeviceByFCMTokenQuery,
			insertDeviceTopic:           postgresInsertDeviceTopicQuery,
			deleteDeviceTopicAll:        postgresDeleteDeviceTopicAllQuery,
			deleteDeviceTopicByFCMToken: postgresDeleteDeviceTopicByFCMTokenQuery,
			deleteDeviceTopicWithToken:  postgresDeleteDeviceTopicWithTokenQuery,
		},
	}
}
