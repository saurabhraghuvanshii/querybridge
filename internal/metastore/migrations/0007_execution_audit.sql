-- Audit trail of query execution (phase 11). An attempt that is allowed has
-- two rows, 'started' (written before anything runs) and 'finished'; one
-- that is refused has a single row. A 'started' without a 'finished' means
-- that the outcome is unknown, for example after a crash. No query text,
-- values or questions. There is no foreign key: the trail outlives the
-- datasource, and refused requests may name one that does not exist.
CREATE TABLE qb_meta.execution_audit (
  id               bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  execution_id     text NOT NULL CHECK (execution_id ~ '^ex_[0-9a-f]{32}$'),
  event            text NOT NULL CHECK (event IN ('started', 'finished', 'refused')),
  at               timestamptz NOT NULL DEFAULT clock_timestamp(),
  request_id       text NOT NULL,
  tenant_id        text NOT NULL,
  application_id   text NOT NULL,
  key_id           text NOT NULL,
  subject          text NOT NULL,
  roles            text[] NOT NULL,
  datasource_id    text,
  plan_id          text,
  policy_revision  integer,
  outcome          text,
  row_count        integer,
  truncated        boolean,
  duration_ms      bigint,
  UNIQUE (execution_id, event),
  CHECK ((event = 'started') = (outcome IS NULL)),
  CHECK ((event = 'finished') = (duration_ms IS NOT NULL))
);

CREATE INDEX execution_audit_tenant_idx ON qb_meta.execution_audit (tenant_id, at);

CREATE FUNCTION qb_meta.execution_audit_append_only() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  RAISE EXCEPTION 'the execution audit is append-only' USING ERRCODE = 'integrity_constraint_violation';
END $$;

CREATE TRIGGER execution_audit_no_change
  BEFORE UPDATE OR DELETE OR TRUNCATE ON qb_meta.execution_audit
  FOR EACH STATEMENT EXECUTE FUNCTION qb_meta.execution_audit_append_only();
