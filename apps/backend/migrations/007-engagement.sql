CREATE TABLE IF NOT EXISTS shop_theme_likes (
    theme_id INT8 NOT NULL REFERENCES themes(id) ON DELETE CASCADE,
    account_id TEXT NOT NULL REFERENCES shop_accounts(id) ON DELETE CASCADE,
    PRIMARY KEY (theme_id, account_id),
    INDEX (account_id)
);

CREATE TABLE IF NOT EXISTS shop_saved_themes (
    account_id TEXT NOT NULL REFERENCES shop_accounts(id) ON DELETE CASCADE,
    theme_id INT8 NOT NULL REFERENCES themes(id) ON DELETE CASCADE,
    PRIMARY KEY (account_id, theme_id),
    INDEX (theme_id)
);
