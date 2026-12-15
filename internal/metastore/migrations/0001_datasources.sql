-- Registered datasources. Metadata only: no customer rows and no secrets.
-- credential_ref is a pointer (env:/file:/vault:) resolved by the execution
-- engine; raw credentials are never accepted or stored.
CREATE TABLE qb_meta.datasources (
  id                    text PRIMARY KEY CHECK (id ~ '^ds_[0-9a-f]{32}$'),
  tenant_id             text NOT NULL CHECK (tenant_id ~ '^[a-z][a-z0-9_]{2,31}$'),
  name                  text NOT NULL CHECK (name ~ '^[a-z][a-z0-9_-]{2,63}$'),
  kind                  text NOT NULL CHECK (kind IN ('postgresql')),
  mode                  text NOT NULL CHECK (mode IN ('generation_only', 'execution')),
  credential_ref        text CHECK (credential_ref ~ '^(env|file|vault):[A-Za-z0-9_./-]{1,200}$'),
  description           text NOT NULL DEFAULT '' CHECK (length(description) <= 500),
  created_by_app        text NOT NULL,
  created_by_subject    text NOT NULL,
  created_at            timestamptz NOT NULL DEFAULT now(),
  updated_at            timestamptz NOT NULL DEFAULT now(),
  UNIQUE (tenant_id, name),
  CHECK ((mode = 'generation_only' AND credential_ref IS NULL)
      OR (mode = 'execution' AND credential_ref IS NOT NULL))
);

CREATE INDEX datasources_tenant_id_idx ON qb_meta.datasources (tenant_id, id);
