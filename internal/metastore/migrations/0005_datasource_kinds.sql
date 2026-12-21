-- Datasource kinds are defined by the adapters compiled into the gateway
-- (phase 09), which validates them on creation. The database only checks the
-- form, so adding an adapter needs no migration. A row whose adapter is no
-- longer present is kept but cannot be queried.
ALTER TABLE qb_meta.datasources
  DROP CONSTRAINT datasources_kind_check,
  ADD CONSTRAINT datasources_kind_check CHECK (kind ~ '^[a-z][a-z0-9_]{1,31}$');
