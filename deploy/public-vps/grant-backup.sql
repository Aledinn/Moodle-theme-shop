-- Run as the database operator in mydb after applying the schema.
CREATE USER IF NOT EXISTS shop_backup;
GRANT CONNECT ON DATABASE mydb TO shop_backup;
GRANT USAGE ON SCHEMA public TO shop_backup;
GRANT SELECT ON TABLE public.themes TO shop_backup;
