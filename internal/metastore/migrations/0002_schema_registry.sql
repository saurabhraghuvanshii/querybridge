-- Schema registry (phase 03): versioned, immutable schema snapshots and
-- developer overrides per datasource. Metadata only: no customer rows.

-- Optional reference to a DSN the gateway may use to introspect the
-- datasource. Tenant-namespaced (env:QB_DSN_<TENANT>__<NAME> or
-- file:<tenant>/<name>); the API enforces the namespace, the database
-- enforces the general reference shape. Allowed in generation_only mode:
-- introspection reads catalog metadata only.
ALTER TABLE qb_meta.datasources
  ADD COLUMN introspection_credential_ref text
    CHECK (introspection_credential_ref ~ '^(env|file|vault):[A-Za-z0-9_./-]{1,200}$');

-- Composite key so registry rows can reference (tenant_id, id) and a row can
-- never belong to a different tenant than its datasource.
ALTER TABLE qb_meta.datasources
  ADD CONSTRAINT datasources_tenant_id_id_key UNIQUE (tenant_id, id);

CREATE TABLE qb_meta.schema_snapshots (
  tenant_id           text NOT NULL,
  datasource_id       text NOT NULL,
  version             integer NOT NULL CHECK (version > 0),
  content_sha256      text NOT NULL CHECK (content_sha256 ~ '^[0-9a-f]{64}$'),
  format              text NOT NULL CHECK (format = 'qb.schema/v1'),
  method              text NOT NULL CHECK (method IN ('introspection', 'upload')),
  resource_count      integer NOT NULL CHECK (resource_count >= 0),
  relationship_count  integer NOT NULL CHECK (relationship_count >= 0),
  warning_count       integer NOT NULL CHECK (warning_count >= 0),
  document            jsonb NOT NULL,
  created_by_app      text NOT NULL,
  created_by_subject  text NOT NULL,
  created_at          timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (datasource_id, version),
  FOREIGN KEY (tenant_id, datasource_id)
    REFERENCES qb_meta.datasources (tenant_id, id) ON DELETE CASCADE
);

-- Snapshots are immutable once written.
CREATE FUNCTION qb_meta.schema_snapshots_immutable() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  RAISE EXCEPTION 'schema snapshots are immutable' USING ERRCODE = 'integrity_constraint_violation';
END $$;

CREATE TRIGGER schema_snapshots_no_update
  BEFORE UPDATE ON qb_meta.schema_snapshots
  FOR EACH ROW EXECUTE FUNCTION qb_meta.schema_snapshots_immutable();

CREATE TABLE qb_meta.schema_overrides (
  tenant_id           text NOT NULL,
  datasource_id       text NOT NULL,
  revision            integer NOT NULL CHECK (revision > 0),
  document            jsonb NOT NULL,
  updated_by_app      text NOT NULL,
  updated_by_subject  text NOT NULL,
  updated_at          timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (datasource_id),
  FOREIGN KEY (tenant_id, datasource_id)
    REFERENCES qb_meta.datasources (tenant_id, id) ON DELETE CASCADE
);
