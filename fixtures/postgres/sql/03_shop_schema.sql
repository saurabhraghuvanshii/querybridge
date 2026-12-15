-- Synthetic multi-tenant e-commerce schema (run as superuser in shop_fixture).
-- All data is fabricated. Every tenant-scoped table carries tenant_id, and
-- child -> parent foreign keys include tenant_id so cross-tenant references
-- are structurally impossible. Composite keys, a bridge table (order_items),
-- enums, NULL-able columns and comments are present on purpose: later phases
-- test introspection, graph paths and null semantics against them.
--
-- DESTRUCTIVE: recreates schema "shop". Guarded to the fixture database only.
\set ON_ERROR_STOP on

DO $$
BEGIN
  IF current_database() <> 'shop_fixture' THEN
    RAISE EXCEPTION 'refusing to (re)create fixture schema in database %', current_database();
  END IF;
END $$;

DROP SCHEMA IF EXISTS shop CASCADE;
CREATE SCHEMA shop AUTHORIZATION shop_owner;
REVOKE ALL ON SCHEMA public FROM PUBLIC;
SET search_path = shop;
SET ROLE shop_owner;

CREATE TYPE customer_tier AS ENUM ('standard', 'silver', 'gold');
CREATE TYPE order_status AS ENUM ('pending', 'paid', 'shipped', 'delivered', 'cancelled', 'refunded');

CREATE TABLE tenants (
  id          text PRIMARY KEY CHECK (id ~ '^[a-z][a-z0-9_]{2,31}$'),
  name        text NOT NULL,
  region      text NOT NULL,
  created_at  timestamptz NOT NULL
);
COMMENT ON TABLE tenants IS 'Merchant accounts. Each tenant sees only its own data.';

CREATE TABLE customers (
  id          bigint PRIMARY KEY,
  tenant_id   text NOT NULL REFERENCES tenants (id),
  email       text NOT NULL,
  full_name   text NOT NULL,
  country     char(2),            -- NULL = unknown country (null-semantics fixture)
  tier        customer_tier NOT NULL DEFAULT 'standard',
  created_at  timestamptz NOT NULL,
  UNIQUE (tenant_id, id),
  UNIQUE (tenant_id, email)
);
COMMENT ON TABLE customers IS 'People who buy from a tenant. Also called shoppers or buyers.';
COMMENT ON COLUMN customers.country IS 'ISO 3166-1 alpha-2 country code; NULL when unknown.';
COMMENT ON COLUMN customers.tier IS 'Loyalty tier.';

CREATE TABLE products (
  id          bigint PRIMARY KEY,
  tenant_id   text NOT NULL REFERENCES tenants (id),
  sku         text NOT NULL,
  name        text NOT NULL,
  category    text NOT NULL,
  unit_price  numeric(12,2) NOT NULL CHECK (unit_price >= 0),
  active      boolean NOT NULL DEFAULT true,
  UNIQUE (tenant_id, id),
  UNIQUE (tenant_id, sku)
);
COMMENT ON TABLE products IS 'Catalog items sold by a tenant. Also called items or SKUs.';
COMMENT ON COLUMN products.unit_price IS 'Current list price in the tenant currency.';

CREATE TABLE orders (
  id            bigint PRIMARY KEY,
  tenant_id     text NOT NULL,
  customer_id   bigint NOT NULL,
  status        order_status NOT NULL,
  currency      char(3) NOT NULL DEFAULT 'USD',
  placed_at     timestamptz NOT NULL,
  total_amount  numeric(12,2) NOT NULL DEFAULT 0 CHECK (total_amount >= 0),
  UNIQUE (tenant_id, id),
  FOREIGN KEY (tenant_id, customer_id) REFERENCES customers (tenant_id, id)
);
COMMENT ON TABLE orders IS 'Purchases placed by customers. Revenue is the sum of total_amount for non-cancelled orders.';
COMMENT ON COLUMN orders.total_amount IS 'Sum of line amounts at time of purchase.';
CREATE INDEX orders_tenant_placed_at_idx ON orders (tenant_id, placed_at);
CREATE INDEX orders_tenant_customer_idx ON orders (tenant_id, customer_id);

-- Bridge table between orders and products with a composite primary key.
CREATE TABLE order_items (
  order_id    bigint NOT NULL,
  line_no     smallint NOT NULL CHECK (line_no > 0),
  tenant_id   text NOT NULL,
  product_id  bigint NOT NULL,
  quantity    integer NOT NULL CHECK (quantity > 0),
  unit_price  numeric(12,2) NOT NULL CHECK (unit_price >= 0),
  PRIMARY KEY (order_id, line_no),
  FOREIGN KEY (tenant_id, order_id) REFERENCES orders (tenant_id, id) ON DELETE CASCADE,
  FOREIGN KEY (tenant_id, product_id) REFERENCES products (tenant_id, id)
);
COMMENT ON TABLE order_items IS 'Order lines linking orders to products (many-to-many bridge).';
CREATE INDEX order_items_tenant_product_idx ON order_items (tenant_id, product_id);

CREATE TABLE refunds (
  id          bigint PRIMARY KEY,
  tenant_id   text NOT NULL,
  order_id    bigint NOT NULL,
  amount      numeric(12,2) NOT NULL CHECK (amount > 0),
  reason      text,               -- NULL = no reason recorded
  created_at  timestamptz NOT NULL,
  FOREIGN KEY (tenant_id, order_id) REFERENCES orders (tenant_id, id)
);
COMMENT ON TABLE refunds IS 'Money returned to customers for an order. An order may have multiple refunds.';
CREATE INDEX refunds_tenant_order_idx ON refunds (tenant_id, order_id);

RESET ROLE;

-- Least privilege: the read-only login can only SELECT within schema shop.
GRANT USAGE ON SCHEMA shop TO qb_readonly;
GRANT SELECT ON ALL TABLES IN SCHEMA shop TO qb_readonly;
