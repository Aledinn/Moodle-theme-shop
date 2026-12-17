-- Run as shop_migrator after both migrations, connected to mydb.
GRANT SELECT ON TABLE public.themes TO shop_app;
REVOKE INSERT ON TABLE public.themes FROM shop_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON TABLE
    public.shop_accounts, public.shop_passkeys, public.shop_sessions, public.shop_challenges
    TO shop_app;
