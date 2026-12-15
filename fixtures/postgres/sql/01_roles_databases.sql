-- Roles and databases for the LOCAL fixture environment only.
--
--   querybridge_meta : control-plane metadata store (owned by qb_meta).
--   shop_fixture     : synthetic multi-tenant e-commerce datasource standing in
--                      for a customer database. Owned by NOLOGIN shop_owner.
--   qb_readonly      : least-privilege login used by later execution phases;
--                      SELECT only, read-only transactions, bounded statements.
--
-- Passwords arrive as psql variables (:'meta_password', :'readonly_password').

CREATE ROLE qb_meta LOGIN PASSWORD :'meta_password';
CREATE ROLE shop_owner NOLOGIN;
CREATE ROLE qb_readonly LOGIN PASSWORD :'readonly_password'
  NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT NOREPLICATION NOBYPASSRLS
  CONNECTION LIMIT 20;

ALTER ROLE qb_readonly SET default_transaction_read_only = on;
ALTER ROLE qb_readonly SET statement_timeout = '5s';
ALTER ROLE qb_readonly SET idle_in_transaction_session_timeout = '10s';

CREATE DATABASE querybridge_meta OWNER qb_meta;
CREATE DATABASE shop_fixture OWNER shop_owner;

-- Nobody but explicitly granted roles may connect to either database.
REVOKE ALL ON DATABASE querybridge_meta FROM PUBLIC;
REVOKE ALL ON DATABASE shop_fixture FROM PUBLIC;
GRANT CONNECT ON DATABASE querybridge_meta TO qb_meta;
GRANT CONNECT ON DATABASE shop_fixture TO qb_readonly;
