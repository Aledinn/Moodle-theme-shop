ALTER TABLE shop_accounts ADD COLUMN IF NOT EXISTS created_at TIMESTAMPTZ NOT NULL DEFAULT now();

CREATE TABLE IF NOT EXISTS shop_abuse_counters (
    scope TEXT NOT NULL,
    subject BYTES NOT NULL,
    bucket INT8 NOT NULL,
    hits INT8 NOT NULL CHECK (hits > 0),
    expires_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (scope, subject, bucket)
) WITH (ttl_expiration_expression = 'expires_at', ttl_job_cron = '@hourly');

CREATE TABLE IF NOT EXISTS shop_ip_restrictions (
    subject BYTES PRIMARY KEY,
    expires_at TIMESTAMPTZ NOT NULL
) WITH (ttl_expiration_expression = 'expires_at', ttl_job_cron = '@hourly');
