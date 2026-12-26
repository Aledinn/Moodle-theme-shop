CREATE TABLE IF NOT EXISTS shop_theme_comments (
    id INT8 PRIMARY KEY DEFAULT unique_rowid(),
    theme_id INT8 NOT NULL REFERENCES themes(id) ON DELETE CASCADE,
    owner_id TEXT REFERENCES shop_accounts(id) ON DELETE SET NULL,
    request_key UUID NOT NULL,
    body TEXT NOT NULL CHECK (length(body) <= 2000),
    state TEXT NOT NULL CHECK (state IN ('visible','pending','hidden','deleted')),
    revision INT8 NOT NULL DEFAULT 1,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    edited_at TIMESTAMPTZ,
    UNIQUE (owner_id, request_key),
    INDEX (theme_id, state, id),
    INDEX (state, id)
);

CREATE TABLE IF NOT EXISTS shop_comment_reports (
    id INT8 PRIMARY KEY DEFAULT unique_rowid(),
    comment_id INT8 NOT NULL REFERENCES shop_theme_comments(id) ON DELETE CASCADE,
    reporter_id TEXT REFERENCES shop_accounts(id) ON DELETE SET NULL,
    revision INT8 NOT NULL,
    reason TEXT NOT NULL,
    body TEXT NOT NULL,
    resolution TEXT,
    INDEX (resolution, id)
);

CREATE UNIQUE INDEX IF NOT EXISTS shop_comment_reports_open_reporter
    ON shop_comment_reports (comment_id, revision, reporter_id) WHERE resolution IS NULL;
