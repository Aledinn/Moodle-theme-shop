-- Run as shop_migrator after all schema migrations, connected to mydb.
GRANT SELECT ON TABLE public.themes TO shop_app;
REVOKE INSERT ON TABLE public.themes FROM shop_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON TABLE
    public.shop_accounts, public.shop_passkeys, public.shop_sessions, public.shop_challenges, public.shop_agreements
    TO shop_app;
