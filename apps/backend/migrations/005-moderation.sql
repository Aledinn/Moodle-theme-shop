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
    decision_content JSONB,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    INDEX (owner_id, id),
    INDEX (state, id)
);

ALTER TABLE themes ADD COLUMN IF NOT EXISTS publication_revision INT8 NOT NULL DEFAULT 1;

CREATE TABLE IF NOT EXISTS shop_theme_report_evidence (
    theme_key INT8 NOT NULL,
    publication_revision INT8 NOT NULL,
    content JSONB NOT NULL,
    PRIMARY KEY (theme_key, publication_revision)
);

CREATE TABLE IF NOT EXISTS shop_theme_reports (
    id INT8 PRIMARY KEY DEFAULT unique_rowid(),
    theme_id INT8 REFERENCES themes(id) ON DELETE SET NULL,
    reporter_id TEXT REFERENCES shop_accounts(id) ON DELETE SET NULL,
    owner_id TEXT REFERENCES shop_accounts(id) ON DELETE SET NULL,
    publication_revision INT8 NOT NULL,
    evidence_theme_key INT8 NOT NULL,
    FOREIGN KEY (evidence_theme_key, publication_revision)
        REFERENCES shop_theme_report_evidence (theme_key, publication_revision),
    reason TEXT NOT NULL,
    resolution TEXT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    INDEX (resolution, id)
);

CREATE UNIQUE INDEX IF NOT EXISTS shop_theme_reports_open_reporter
    ON shop_theme_reports (theme_id, publication_revision, reporter_id) WHERE resolution IS NULL;

CREATE TABLE IF NOT EXISTS shop_moderation_audit (
    id INT8 PRIMARY KEY DEFAULT unique_rowid(),
    actor_id TEXT REFERENCES shop_accounts(id) ON DELETE SET NULL,
    action TEXT NOT NULL,
    target TEXT NOT NULL,
    target_account_id TEXT REFERENCES shop_accounts(id) ON DELETE SET NULL,
    reason TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

ALTER TABLE shop_accounts ADD COLUMN IF NOT EXISTS banned_until TIMESTAMPTZ;

CREATE TABLE IF NOT EXISTS shop_moderation_appeals (
    id INT8 PRIMARY KEY DEFAULT unique_rowid(),
    submission_id INT8 NOT NULL REFERENCES shop_theme_submissions(id) ON DELETE CASCADE,
    revision INT8 NOT NULL,
    reason TEXT NOT NULL,
    decision_reason TEXT NOT NULL,
    decision_content JSONB NOT NULL,
    resolution TEXT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (submission_id, revision),
    INDEX (resolution, id)
);

CREATE UNIQUE INDEX IF NOT EXISTS shop_moderation_appeals_one_open
    ON shop_moderation_appeals (submission_id) WHERE resolution IS NULL;
