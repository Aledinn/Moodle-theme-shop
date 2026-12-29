-- Run as shop_migrator after all schema migrations, connected to mydb.
GRANT SELECT ON TABLE public.themes TO shop_app;
REVOKE INSERT ON TABLE public.themes FROM shop_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON TABLE
    public.shop_accounts, public.shop_passkeys, public.shop_sessions, public.shop_challenges, public.shop_agreements,
    public.shop_recovery_codes, public.shop_recovery_tokens, public.shop_recovery_limits
    TO shop_app;
GRANT SELECT ON TABLE public.shop_theme_submissions, public.shop_theme_reports, public.shop_theme_report_evidence, public.shop_moderation_appeals TO shop_app;
GRANT SELECT, INSERT, UPDATE ON TABLE public.shop_abuse_counters TO shop_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON TABLE public.shop_ip_restrictions TO shop_app;
GRANT INSERT ON TABLE public.shop_moderation_audit TO shop_app;
GRANT SELECT, INSERT, DELETE ON TABLE public.shop_theme_likes, public.shop_saved_themes TO shop_app;
GRANT SELECT ON TABLE public.shop_theme_comments, public.shop_comment_reports TO shop_app;
