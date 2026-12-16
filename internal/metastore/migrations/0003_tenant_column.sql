-- Tenant scoping of compiled queries (phase 05). When set, every table a
-- compiled query references is restricted to rows whose tenant_column equals
-- the authenticated principal's tenant; tables without that column cannot be
-- queried (fail closed). NULL means compiled SQL is not tenant-scoped.
-- Identifier rules match the schema registry: 1-63 bytes, no dots, no
-- control characters.
ALTER TABLE qb_meta.datasources
  ADD COLUMN tenant_column text
    CHECK (octet_length(tenant_column) BETWEEN 1 AND 63
           AND strpos(tenant_column, '.') = 0
           AND tenant_column !~ '[[:cntrl:]]');
