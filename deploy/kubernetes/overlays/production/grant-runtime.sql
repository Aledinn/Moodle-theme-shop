-- Run as shop_migrator after the schema migration, connected to mydb.
GRANT SELECT, INSERT ON TABLE public.themes TO shop_app;
