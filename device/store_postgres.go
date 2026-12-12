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
		SELECT d.id, d.fcm_token, d.platform, d.user_id, d.muted_until, t.muted_until, t.min_priority
		FROM device_topic t
		JOIN device d ON d.id = t.device_id
		WHERE t.topic = $1 AND NOT d.fcm_topics
	`
	postgresInsertDeviceQuery = `
		INSERT INTO device (id, fcm_token, platform, version, user_id, user_token, last_ip, muted_until, fcm_topics, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
	`
	postgresUpdateDeviceQuery = `
		UPDATE device
		SET fcm_token = $1, platform = $2, version = $3, user_id = $4, user_token = $5, last_ip = $6, muted_until = $7, fcm_topics = $8, updated_at = $9
		WHERE id = $10
	`
	postgresDeleteDeviceQuery           = `DELETE FROM device WHERE id = $1`
	postgresDeleteDeviceByFCMTokenQuery = `DELETE FROM device WHERE fcm_token = $1 AND id <> $2`
	postgresInsertDeviceTopicQuery      = `INSERT INTO device_topic (device_id, topic, muted_until, min_priority) VALUES ($1, $2, $3, $4)`
	postgresDeleteDeviceTopicAllQuery   = `DELETE FROM device_topic WHERE device_id = $1`
)

// NewPostgresStore creates a device store on the shared PostgreSQL pool, whose user schema holds the device tables
func NewPostgresStore(d *db.DB) *Store {
	return &Store{
		db: d,
		queries: queries{
			selectDeviceIDByID:       postgresSelectDeviceIDByIDQuery,
			selectDeviceIDByFCMToken: postgresSelectDeviceIDByFCMTokenQuery,
			selectDeviceCount:        postgresSelectDeviceCountQuery,
			selectTargetsForTopic:    postgresSelectTargetsForTopicQuery,
			insertDevice:             postgresInsertDeviceQuery,
			updateDevice:             postgresUpdateDeviceQuery,
			deleteDevice:             postgresDeleteDeviceQuery,
			deleteDeviceByFCMToken:   postgresDeleteDeviceByFCMTokenQuery,
			insertDeviceTopic:        postgresInsertDeviceTopicQuery,
			deleteDeviceTopicAll:     postgresDeleteDeviceTopicAllQuery,
		},
	}
}
