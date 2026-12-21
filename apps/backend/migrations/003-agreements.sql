ALTER TABLE shop_challenges ADD COLUMN IF NOT EXISTS agreement_version TEXT NOT NULL DEFAULT '';
CREATE TABLE IF NOT EXISTS shop_agreements (
    account_id TEXT NOT NULL REFERENCES shop_accounts(id) ON DELETE CASCADE,
    version TEXT NOT NULL,
    accepted_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (account_id, version)
);
