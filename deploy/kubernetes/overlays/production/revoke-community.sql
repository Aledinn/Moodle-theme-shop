-- Stop public community writes and revert the rollout before running this as
-- the schema owner. Existing read grants remain available.
REVOKE INSERT, UPDATE, DELETE ON TABLE public.themes FROM shop_app;
REVOKE INSERT, UPDATE ON TABLE public.shop_theme_submissions,
    public.shop_theme_reports, public.shop_moderation_appeals,
    public.shop_theme_comments, public.shop_comment_reports FROM shop_app;
REVOKE INSERT ON TABLE public.shop_theme_report_evidence FROM shop_app;
REVOKE DELETE ON TABLE public.shop_theme_comments, public.shop_comment_reports FROM shop_app;
REVOKE SELECT, UPDATE ON TABLE public.shop_moderation_audit FROM shop_app;
