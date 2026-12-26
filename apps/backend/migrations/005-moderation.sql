-- Existing catalog rows remain operator-curated. No owner is inferred from author text.
-- The themes table is the public projection. Drafts are stored separately.
CREATE TABLE IF NOT EXISTS shop_theme_submissions (
    id INT8 PRIMARY KEY DEFAULT unique_rowid(),
    owner_id TEXT REFERENCES shop_accounts(id) ON DELETE SET NULL,
    candidate JSONB NOT NULL,
    revision INT8 NOT NULL DEFAULT 1,
    state TEXT NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'approved', 'rejected', 'unpublished')),
    public_id INT8 UNIQUE REFERENCES themes(id) ON DELETE SET NULL,
    reason TEXT NOT NULL DEFAULT '',
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    INDEX (owner_id, id),
    INDEX (state, id)
);

CREATE TABLE IF NOT EXISTS shop_theme_reports (
    id INT8 PRIMARY KEY DEFAULT unique_rowid(),
    theme_id INT8 REFERENCES themes(id) ON DELETE SET NULL,
    reporter_id TEXT REFERENCES shop_accounts(id) ON DELETE SET NULL,
    reason TEXT NOT NULL,
    resolution TEXT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (theme_id, reporter_id),
    INDEX (resolution, id)
);

CREATE TABLE IF NOT EXISTS shop_moderation_audit (
    id INT8 PRIMARY KEY DEFAULT unique_rowid(),
    actor_id TEXT REFERENCES shop_accounts(id) ON DELETE SET NULL,
    action TEXT NOT NULL,
    target TEXT NOT NULL,
    reason TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

ALTER TABLE shop_accounts ADD COLUMN IF NOT EXISTS banned_until TIMESTAMPTZ;
