-- Smart schedule + cross-device QR login (Phase 1A).
-- QR sessions store only hashes of challenge and poll secrets; the ephemeral
-- private key is a vault blob wiped to '{}' on approval.
-- Smart offering cache is global per term; user/plan snapshots are per user.

CREATE TABLE IF NOT EXISTS qr_auth_sessions (
	id                TEXT        PRIMARY KEY,
	challenge_id_hash TEXT        NOT NULL UNIQUE,
	poll_secret_hash  TEXT        NOT NULL,
	client_name       TEXT        NOT NULL DEFAULT '',
	platform          TEXT        NOT NULL DEFAULT '',
	sealed_eph_priv   JSONB       NOT NULL DEFAULT '{}'::jsonb,
	status            TEXT        NOT NULL,
	user_id           TEXT        NOT NULL DEFAULT '',
	attempts          INTEGER     NOT NULL DEFAULT 0,
	expires_at        TIMESTAMPTZ NOT NULL,
	created_at        TIMESTAMPTZ NOT NULL
);

CREATE INDEX IF NOT EXISTS qr_auth_sessions_expires_idx ON qr_auth_sessions(expires_at);

CREATE TABLE IF NOT EXISTS smart_offerings_cache (
	term_code               TEXT        PRIMARY KEY,
	payload_gzip            BYTEA       NOT NULL DEFAULT ''::bytea,
	record_count            INTEGER     NOT NULL DEFAULT 0,
	etag                    TEXT        NOT NULL DEFAULT '',
	fetched_at              TIMESTAMPTZ,
	last_refresh_attempt_at TIMESTAMPTZ,
	refresh_status          TEXT        NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS smart_user_snapshots (
	user_id                TEXT        NOT NULL,
	term_code              TEXT        NOT NULL,
	plan_id                TEXT        NOT NULL DEFAULT '',
	student_schedule_json  JSONB,
	schedule_fetched_at    TIMESTAMPTZ,
	added_keys_json        JSONB       NOT NULL DEFAULT '[]'::jsonb,
	removed_keys_json      JSONB       NOT NULL DEFAULT '[]'::jsonb,
	using_class_curriculum BOOLEAN     NOT NULL DEFAULT FALSE,
	class_meta_json        JSONB,
	draft_updated_at       TIMESTAMPTZ,
	updated_at             TIMESTAMPTZ NOT NULL,
	PRIMARY KEY (user_id, term_code)
);

CREATE INDEX IF NOT EXISTS smart_user_snapshots_term_idx ON smart_user_snapshots(term_code);

CREATE TABLE IF NOT EXISTS smart_plan_snapshots (
	user_id      TEXT        NOT NULL,
	plan_key     TEXT        NOT NULL,
	outcome_json JSONB       NOT NULL DEFAULT '{}'::jsonb,
	fetched_at   TIMESTAMPTZ NOT NULL,
	PRIMARY KEY (user_id, plan_key)
);
