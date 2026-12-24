-- Keep verified addresses separate from the legacy unverified field. An
-- older replica may still write the legacy field during a rollout.
ALTER TABLE shop_accounts ADD COLUMN IF NOT EXISTS verified_recovery_email TEXT;
UPDATE shop_accounts SET recovery_email = NULL WHERE recovery_email IS NOT NULL;

CREATE TABLE IF NOT EXISTS shop_recovery_codes (
    account_id TEXT NOT NULL REFERENCES shop_accounts(id) ON DELETE CASCADE,
    token_hash BYTES NOT NULL,
    PRIMARY KEY (account_id, token_hash)
);

CREATE TABLE IF NOT EXISTS shop_recovery_tokens (
    token_hash BYTES PRIMARY KEY,
    account_id TEXT NOT NULL REFERENCES shop_accounts(id) ON DELETE CASCADE,
    purpose TEXT NOT NULL CHECK (purpose IN ('verify', 'email', 'enroll')),
    address TEXT,
    ceremony JSONB,
    expires_at TIMESTAMPTZ NOT NULL,
    INDEX (account_id, purpose)
) WITH (ttl_expiration_expression = 'expires_at', ttl_job_cron = '@hourly');

CREATE TABLE IF NOT EXISTS shop_recovery_limits (
    scope TEXT NOT NULL,
    subject BYTES NOT NULL,
    bucket INT8 NOT NULL,
    hits INT8 NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (scope, subject, bucket)
) WITH (ttl_expiration_expression = 'expires_at', ttl_job_cron = '@hourly');
