package user

import (
	"heckel.io/ntfy/v2/db/schema"
	"heckel.io/ntfy/v2/device"
)

// Initial PostgreSQL schema
const (
	postgresCreateTablesQueries = `
		CREATE TABLE IF NOT EXISTS tier (
			id TEXT PRIMARY KEY,
			code TEXT NOT NULL,
			name TEXT NOT NULL,
			messages_limit BIGINT NOT NULL,
			messages_expiry_duration BIGINT NOT NULL,
			emails_limit BIGINT NOT NULL,
			calls_limit BIGINT NOT NULL,
			reservations_limit BIGINT NOT NULL,
			attachment_file_size_limit BIGINT NOT NULL,
			attachment_total_size_limit BIGINT NOT NULL,
			attachment_expiry_duration BIGINT NOT NULL,
			attachment_bandwidth_limit BIGINT NOT NULL,
			stripe_monthly_price_id TEXT,
			stripe_yearly_price_id TEXT,
			UNIQUE(code),
			UNIQUE(stripe_monthly_price_id),
			UNIQUE(stripe_yearly_price_id)
		);
		CREATE TABLE IF NOT EXISTS "user" (
		    id TEXT PRIMARY KEY,
			tier_id TEXT REFERENCES tier(id),
			user_name TEXT NOT NULL UNIQUE,
			pass TEXT NOT NULL,
			role TEXT NOT NULL CHECK (role IN ('anonymous', 'admin', 'user')),
			prefs JSONB NOT NULL DEFAULT '{}',
			sync_topic TEXT NOT NULL,
			provisioned BOOLEAN NOT NULL,
			terms_accepted BIGINT,
			stats_messages BIGINT NOT NULL DEFAULT 0,
			stats_emails BIGINT NOT NULL DEFAULT 0,
			stats_calls BIGINT NOT NULL DEFAULT 0,
			stripe_customer_id TEXT UNIQUE,
			stripe_subscription_id TEXT UNIQUE,
			stripe_subscription_status TEXT,
			stripe_subscription_interval TEXT,
			stripe_subscription_paid_until BIGINT,
			stripe_subscription_cancel_at BIGINT,
			created BIGINT NOT NULL,
			deleted BIGINT
		);
		CREATE TABLE IF NOT EXISTS user_access (
			user_id TEXT NOT NULL REFERENCES "user"(id) ON DELETE CASCADE,
			topic TEXT NOT NULL,
			read BOOLEAN NOT NULL,
			write BOOLEAN NOT NULL,
			owner_user_id TEXT REFERENCES "user"(id) ON DELETE CASCADE,
			provisioned BOOLEAN NOT NULL,
			PRIMARY KEY (user_id, topic)
		);
		CREATE TABLE IF NOT EXISTS user_token (
			user_id TEXT NOT NULL REFERENCES "user"(id) ON DELETE CASCADE,
			token TEXT NOT NULL UNIQUE,
			label TEXT NOT NULL,
			last_access BIGINT NOT NULL,
			last_origin TEXT NOT NULL,
			expires BIGINT NOT NULL,
			provisioned BOOLEAN NOT NULL,
			PRIMARY KEY (user_id, token)
		);
		CREATE TABLE IF NOT EXISTS user_phone (
			user_id TEXT NOT NULL REFERENCES "user"(id) ON DELETE CASCADE,
			phone_number TEXT NOT NULL,
			PRIMARY KEY (user_id, phone_number)
		);
		CREATE TABLE IF NOT EXISTS user_email (
			user_id TEXT NOT NULL REFERENCES "user"(id) ON DELETE CASCADE,
			email TEXT NOT NULL,
			is_primary BOOLEAN NOT NULL DEFAULT FALSE,
			PRIMARY KEY (user_id, email)
		);
		CREATE UNIQUE INDEX idx_user_email_primary_user ON user_email (user_id) WHERE is_primary;
		CREATE UNIQUE INDEX idx_user_email_primary_addr ON user_email (email) WHERE is_primary;
		CREATE TABLE IF NOT EXISTS user_magic_link (
			token_hash TEXT NOT NULL,
			kind TEXT NOT NULL,
			user_id TEXT NOT NULL REFERENCES "user"(id) ON DELETE CASCADE,
			email TEXT,
			expires BIGINT NOT NULL,
			created BIGINT NOT NULL,
			PRIMARY KEY (token_hash)
		);
		CREATE INDEX idx_magic_link_user_kind ON user_magic_link (user_id, kind);
		INSERT INTO "user" (id, user_name, pass, role, sync_topic, provisioned, created)
		VALUES ('` + everyoneID + `', '*', '', 'anonymous', '', false, EXTRACT(EPOCH FROM NOW())::BIGINT)
		ON CONFLICT (id) DO NOTHING;
	`
)

const (
	postgresMigrate6To7UpdateQueries = `
		CREATE TABLE IF NOT EXISTS user_email (
			user_id TEXT NOT NULL REFERENCES "user"(id) ON DELETE CASCADE,
			email TEXT NOT NULL,
			PRIMARY KEY (user_id, email)
		);
	`

	// 7 -> 8: primary (recovery) email + magic-link table for verification/reset.
	// No backfill -- existing verified emails stay non-primary.
	postgresMigrate7To8UpdateQueries = `
		ALTER TABLE user_email ADD COLUMN is_primary BOOLEAN NOT NULL DEFAULT FALSE;
		CREATE UNIQUE INDEX idx_user_email_primary_user ON user_email (user_id) WHERE is_primary;
		CREATE UNIQUE INDEX idx_user_email_primary_addr ON user_email (email) WHERE is_primary;
		CREATE TABLE IF NOT EXISTS user_magic_link (
			token_hash TEXT NOT NULL,
			kind TEXT NOT NULL,
			user_id TEXT NOT NULL REFERENCES "user"(id) ON DELETE CASCADE,
			email TEXT,
			expires BIGINT NOT NULL,
			created BIGINT NOT NULL,
			PRIMARY KEY (token_hash)
		);
		CREATE INDEX idx_magic_link_user_kind ON user_magic_link (user_id, kind);
	`
)

// The usage table holds the daily usage counts, one row per key, reused across the key's 24h
// periods (see package limit, which reads and writes it). It lives in the user schema so it shares
// its migrations; in a cluster, every node uses it.
const (
	postgresCreateUsageTableQuery = `
		CREATE TABLE IF NOT EXISTS usage (
			key TEXT NOT NULL PRIMARY KEY,
			period_start BIGINT NOT NULL,
			messages BIGINT NOT NULL DEFAULT 0,
			emails BIGINT NOT NULL DEFAULT 0,
			calls BIGINT NOT NULL DEFAULT 0,
			updated_at BIGINT NOT NULL
		);
		CREATE INDEX IF NOT EXISTS idx_usage_updated_at ON usage (updated_at);
	`

	// 9 -> 10: The usage table replaces the stats_* columns, which stay in the schema but are
	// zeroed, so nothing reads their stale numbers
	postgresMigrate9To10UpdateQueries = postgresCreateUsageTableQuery + `
		UPDATE "user" SET stats_messages = 0, stats_emails = 0, stats_calls = 0;
	`
)

// The topic table is the topics' cluster-wide state (see package topic, which reads and writes it)
const (
	postgresCreateTopicTableQuery = `
		CREATE TABLE IF NOT EXISTS topic (
			topic TEXT NOT NULL PRIMARY KEY,
			rate_visitor_user_id TEXT NOT NULL,
			rate_visitor_ip TEXT NOT NULL,
			first_seen_at BIGINT NOT NULL,
			subscribed_at BIGINT NOT NULL,
			updated_at BIGINT NOT NULL
		);
		CREATE INDEX IF NOT EXISTS idx_topic_updated_at ON topic (updated_at);
	`

	// 10 -> 11: The topic table
	postgresMigrate10To11UpdateQueries = postgresCreateTopicTableQuery
)

// The device tables are the registry for per-device Firebase delivery (see package device, which reads and writes them)
const (
	postgresCreateDeviceTablesQuery = `
		CREATE TABLE IF NOT EXISTS device (
			id TEXT PRIMARY KEY,
			fid TEXT NOT NULL UNIQUE,
			platform TEXT NOT NULL,
			version TEXT NOT NULL,
			user_id TEXT NOT NULL DEFAULT '',
			last_ip TEXT NOT NULL,
			requested_delivery TEXT NOT NULL,
			delivery TEXT NOT NULL,
			created_at BIGINT NOT NULL,
			updated_at BIGINT NOT NULL
		);
		CREATE INDEX IF NOT EXISTS idx_device_user_id ON device (user_id);
		CREATE TABLE IF NOT EXISTS device_topic (
			device_id TEXT NOT NULL REFERENCES device (id) ON DELETE CASCADE,
			topic TEXT NOT NULL,
			PRIMARY KEY (device_id, topic)
		);
		CREATE INDEX IF NOT EXISTS idx_device_topic_topic ON device_topic (topic);
		CREATE INDEX IF NOT EXISTS idx_device_delivery_device ON device (id) WHERE delivery = '` + device.DeliveryDevice + `';
		CREATE INDEX IF NOT EXISTS idx_device_topic_delivery_updated_at ON device (updated_at) WHERE delivery = '` + device.DeliveryTopic + `';
		CREATE INDEX IF NOT EXISTS idx_device_device_delivery_updated_at ON device (updated_at) WHERE delivery = '` + device.DeliveryDevice + `';
	`

	// 11 -> 12: The device tables
	postgresMigrate11To12UpdateQueries = postgresCreateDeviceTablesQuery
)

// 12 -> 13: When the user accepted the terms of service at signup. Existing users have none.
const (
	postgresMigrate12To13UpdateQueries = `
		ALTER TABLE "user" ADD COLUMN terms_accepted BIGINT;
	`
)

// 13 -> 14: What the app received by FCM over the last 72 hours, by path (see device.Received)
const (
	postgresMigrate13To14UpdateQueries = `
		ALTER TABLE device ADD COLUMN received_topic INT NOT NULL DEFAULT 0;
		ALTER TABLE device ADD COLUMN received_device INT NOT NULL DEFAULT 0;
	`
)

// 14 -> 15: Email addresses are stored lowercase, so a lookup can be a plain equality against
// idx_user_email_primary_addr. That index sits on the raw column, so comparing LOWER(email)
// cannot use it and turned every login and every password reset by email into a full scan of
// user_email. Two rows can currently hold one address in different casings, because the index
// is case-sensitive, so those are resolved before the addresses are lowered.
const (
	postgresMigrate14To15UpdateQueries = `
		-- Same account, one address in two casings: keep the primary row, else the smaller address
		DELETE FROM user_email a
		USING user_email b
		WHERE a.user_id = b.user_id
			AND a.email <> b.email
			AND LOWER(a.email) = LOWER(b.email)
			AND (a.is_primary = FALSE OR (a.is_primary = b.is_primary AND a.email > b.email));
		-- Two accounts holding the same address as primary: the account that has had it longest
		-- keeps it, the other keeps it as a verified secondary address
		UPDATE user_email
		SET is_primary = FALSE
		WHERE (user_id, email) IN (
			SELECT l.user_id, l.email
			FROM user_email l
			JOIN "user" lu ON lu.id = l.user_id
			JOIN user_email w ON w.is_primary
				AND w.user_id <> l.user_id
				AND LOWER(w.email) = LOWER(l.email)
			JOIN "user" wu ON wu.id = w.user_id
			WHERE l.is_primary
				AND (wu.created < lu.created OR (wu.created = lu.created AND wu.id < lu.id))
		);
		UPDATE user_email SET email = LOWER(email) WHERE email <> LOWER(email);
	`
)

var (
	postgresCreateTables = schema.AsMigrateFunc(postgresCreateTablesQueries + postgresCreateUsageTableQuery + postgresCreateTopicTableQuery + postgresCreateDeviceTablesQuery + postgresMigrate13To14UpdateQueries)

	// postgresMigrations maps a schema version to the migration upgrading it to the next
	// version. Always append migrations at the end, never insert in the middle.
	postgresMigrations = schema.Migrations{
		{From: 6, To: 7}:   schema.Query(postgresMigrate6To7UpdateQueries),
		{From: 7, To: 8}:   schema.Query(postgresMigrate7To8UpdateQueries),
		{From: 8, To: 9}:   schema.Nop, // 8 -> 9 repairs a SQLite-only foreign key defect; nothing to do on Postgres
		{From: 9, To: 10}:  schema.Query(postgresMigrate9To10UpdateQueries),
		{From: 10, To: 11}: schema.Query(postgresMigrate10To11UpdateQueries),
		{From: 11, To: 12}: schema.Query(postgresMigrate11To12UpdateQueries),
		{From: 12, To: 13}: schema.Query(postgresMigrate12To13UpdateQueries),
		{From: 13, To: 14}: schema.Query(postgresMigrate13To14UpdateQueries),
		{From: 14, To: 15}: schema.Query(postgresMigrate14To15UpdateQueries),
	}
)
