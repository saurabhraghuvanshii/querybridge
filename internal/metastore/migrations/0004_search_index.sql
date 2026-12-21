-- Vocabulary and semantic search index (phase 07). Metadata only: terms are
-- registered by developers, and embeddings are derived from schema metadata
-- and terms. No customer rows are read.

DO $$
BEGIN
  IF NOT has_schema_privilege('public', 'USAGE') OR to_regtype('public.vector') IS NULL THEN
    RAISE EXCEPTION 'pgvector is not usable by role %', current_user
      USING HINT = 'As a superuser in this database: CREATE EXTENSION IF NOT EXISTS vector SCHEMA public; '
        || 'GRANT USAGE ON SCHEMA public TO ' || quote_ident(current_user) || ';';
  END IF;
END $$;

CREATE TABLE qb_meta.vocabularies (
  tenant_id           text NOT NULL,
  datasource_id       text NOT NULL,
  revision            integer NOT NULL CHECK (revision > 0),
  document            jsonb NOT NULL CHECK (jsonb_typeof(document) = 'array'),
  updated_by_app      text NOT NULL,
  updated_by_subject  text NOT NULL,
  updated_at          timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (datasource_id),
  FOREIGN KEY (tenant_id, datasource_id)
    REFERENCES qb_meta.datasources (tenant_id, id) ON DELETE CASCADE
);

-- One vector per (embedder, embedded text). The text is identified by its
-- hash and not stored. Vectors of different embedders may have different
-- dimensions; they are never compared with each other. The key includes the
-- tenant so an upsert can never touch another tenant's row: a mismatched
-- (tenant, datasource) pair is a new row, which the foreign key rejects.
CREATE TABLE qb_meta.search_embeddings (
  tenant_id       text NOT NULL,
  datasource_id   text NOT NULL,
  embedder        text NOT NULL CHECK (length(embedder) BETWEEN 1 AND 200),
  content_sha256  text NOT NULL CHECK (content_sha256 ~ '^[0-9a-f]{64}$'),
  embedding       public.vector NOT NULL,
  PRIMARY KEY (tenant_id, datasource_id, embedder, content_sha256),
  FOREIGN KEY (tenant_id, datasource_id)
    REFERENCES qb_meta.datasources (tenant_id, id) ON DELETE CASCADE
);

-- The metadata versions the last completed refresh was built from.
CREATE TABLE qb_meta.search_indexes (
  tenant_id            text NOT NULL,
  datasource_id        text NOT NULL,
  embedder             text NOT NULL CHECK (length(embedder) BETWEEN 1 AND 200),
  snapshot_version     integer NOT NULL CHECK (snapshot_version > 0),
  overrides_revision   integer NOT NULL CHECK (overrides_revision >= 0),
  vocabulary_revision  integer NOT NULL CHECK (vocabulary_revision >= 0),
  refreshed_at         timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (datasource_id),
  FOREIGN KEY (tenant_id, datasource_id)
    REFERENCES qb_meta.datasources (tenant_id, id) ON DELETE CASCADE
);
