CREATE TABLE IF NOT EXISTS shop_accounts (
    id TEXT PRIMARY KEY,
    nickname TEXT NOT NULL CHECK (nickname ~ '^[A-Za-z0-9_]{3,24}$'),
    nickname_key TEXT AS (lower(nickname)) STORED CONSTRAINT shop_accounts_nickname_key_key UNIQUE,
    role TEXT NOT NULL DEFAULT 'member' CHECK (role IN ('member', 'moderator', 'admin')),
    status TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'banned')),
    recovery_email TEXT
);

CREATE TABLE IF NOT EXISTS shop_passkeys (
    id TEXT PRIMARY KEY,
    account_id TEXT NOT NULL REFERENCES shop_accounts(id) ON DELETE CASCADE,
    credential JSONB NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    INDEX (account_id)
);

CREATE TABLE IF NOT EXISTS shop_sessions (
    id TEXT PRIMARY KEY,
    token_hash BYTES NOT NULL UNIQUE,
    account_id TEXT NOT NULL REFERENCES shop_accounts(id) ON DELETE CASCADE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    verified_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at TIMESTAMPTZ NOT NULL,
    INDEX (account_id)
) WITH (ttl_expiration_expression = 'expires_at', ttl_job_cron = '@hourly');

-- Pending registrations have no account row. Protected ceremonies refer to the
-- active session by its separate public ID and are invalidated with that session.
CREATE TABLE IF NOT EXISTS shop_challenges (
    token_hash BYTES PRIMARY KEY,
    purpose TEXT NOT NULL CHECK (purpose IN ('register', 'login', 'add', 'verify')),
    account_id TEXT NOT NULL,
    nickname TEXT NOT NULL DEFAULT '',
    session_id TEXT REFERENCES shop_sessions(id) ON DELETE CASCADE,
    ceremony JSONB NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    INDEX (account_id)
) WITH (ttl_expiration_expression = 'expires_at', ttl_job_cron = '@hourly');
