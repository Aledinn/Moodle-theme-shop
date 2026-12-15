-- Run through the operator's private SQL tunnel, using an admin certificate.
SET CLUSTER SETTING sql.auth.public_schema_create_privilege.enabled = false;

-- The built-in databases already exist before the cluster setting takes effect.
REVOKE ALL ON DATABASE defaultdb FROM PUBLIC;
REVOKE ALL ON DATABASE postgres FROM PUBLIC;
USE defaultdb;
REVOKE ALL ON SCHEMA public FROM PUBLIC;
USE postgres;
REVOKE ALL ON SCHEMA public FROM PUBLIC;

CREATE DATABASE IF NOT EXISTS mydb;
CREATE USER IF NOT EXISTS shop_migrator;
CREATE USER IF NOT EXISTS shop_app;

REVOKE ALL ON DATABASE mydb FROM PUBLIC;
GRANT CONNECT ON DATABASE mydb TO shop_migrator, shop_app;
USE mydb;
REVOKE ALL ON SCHEMA public FROM PUBLIC;
ALTER SCHEMA public OWNER TO shop_migrator;
GRANT USAGE ON SCHEMA public TO shop_app;

SET CLUSTER SETTING diagnostics.reporting.enabled = false;
SET CLUSTER SETTING sql.log.all_statements.enabled = false;
SET CLUSTER SETTING sql.log.slow_query.latency_threshold = '0s';
