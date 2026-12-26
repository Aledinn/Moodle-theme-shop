-- Run as shop_migrator after all schema migrations, connected to mydb.
GRANT SELECT, INSERT, UPDATE, DELETE ON TABLE public.themes TO shop_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON TABLE
    public.shop_accounts, public.shop_passkeys, public.shop_sessions, public.shop_challenges, public.shop_agreements,
    public.shop_recovery_codes, public.shop_recovery_tokens, public.shop_recovery_limits,
    public.shop_theme_submissions, public.shop_theme_reports
    TO shop_app;
GRANT INSERT ON TABLE public.shop_moderation_audit TO shop_app;
