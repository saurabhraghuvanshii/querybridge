-- Access policies per datasource (phase 10). Every revision is kept as its
-- own immutable row, so it can be told later which rules a query was
-- answered under; the highest revision is in force. The document is json,
-- not jsonb: jsonb rewrites numbers, and the content hash must still match.
CREATE TABLE qb_meta.policies (
  tenant_id           text NOT NULL,
  datasource_id       text NOT NULL,
  revision            integer NOT NULL CHECK (revision > 0),
  sha256              text NOT NULL CHECK (sha256 ~ '^[0-9a-f]{64}$'),
  document            json NOT NULL,
  created_by_app      text NOT NULL,
  created_by_subject  text NOT NULL,
  created_at          timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (datasource_id, revision),
  FOREIGN KEY (tenant_id, datasource_id)
    REFERENCES qb_meta.datasources (tenant_id, id) ON DELETE CASCADE
);

CREATE FUNCTION qb_meta.policies_immutable() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  RAISE EXCEPTION 'policy revisions are immutable' USING ERRCODE = 'integrity_constraint_violation';
END $$;

CREATE TRIGGER policies_no_update
  BEFORE UPDATE ON qb_meta.policies
  FOR EACH ROW EXECUTE FUNCTION qb_meta.policies_immutable();
