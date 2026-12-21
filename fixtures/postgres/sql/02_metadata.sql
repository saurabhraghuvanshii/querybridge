-- Control-plane metadata database bootstrap (run as superuser in
-- querybridge_meta). Registry/index tables are introduced by later phases via
-- versioned migrations; phase 01 only provisions the extension and schema.
CREATE EXTENSION IF NOT EXISTS vector;
REVOKE ALL ON SCHEMA public FROM PUBLIC;
-- pgvector's type and operators live in public; the owner may use, not create.
GRANT USAGE ON SCHEMA public TO qb_meta;
CREATE SCHEMA IF NOT EXISTS qb_meta AUTHORIZATION qb_meta;
ALTER ROLE qb_meta IN DATABASE querybridge_meta SET search_path = qb_meta;
