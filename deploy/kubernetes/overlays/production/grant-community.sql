-- Apply as the schema owner only when activating the public community profile.
GRANT INSERT, UPDATE, DELETE ON TABLE public.themes TO shop_app;
GRANT INSERT, UPDATE ON TABLE public.shop_theme_submissions,
    public.shop_theme_reports, public.shop_moderation_appeals,
    public.shop_theme_comments, public.shop_comment_reports TO shop_app;
GRANT INSERT ON TABLE public.shop_theme_report_evidence TO shop_app;
-- Unpublishing a theme cascades through comments and their reports.
GRANT DELETE ON TABLE public.shop_theme_comments, public.shop_comment_reports TO shop_app;
-- Account deletion clears audit identity references while retaining decisions.
GRANT SELECT, UPDATE ON TABLE public.shop_moderation_audit TO shop_app;
