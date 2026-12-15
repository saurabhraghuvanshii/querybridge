-- Deterministic synthetic seed for shop_fixture. No random(), no now():
-- every run produces byte-identical data so tests can assert exact results.
-- Emails use the reserved .example TLD (RFC 2606). All names are fictional.
--
-- Shape per tenant (3 tenants):
--   20 customers  (customer 20 never orders; customers 7 and 17 have NULL country)
--   10 products   (product 10 is inactive and never ordered)
--   50 orders     (status cycles by order number; 1-3 lines each)
--   refunds       (full refunds for 'refunded' orders, some split in two;
--                  partial refunds with NULL reason for some delivered orders)
\set ON_ERROR_STOP on

DO $$
BEGIN
  IF current_database() <> 'shop_fixture' THEN
    RAISE EXCEPTION 'refusing to seed fixture data in database %', current_database();
  END IF;
END $$;

SET search_path = shop;
SET ROLE shop_owner;
BEGIN;

TRUNCATE refunds, order_items, orders, products, customers, tenants;

INSERT INTO tenants (id, name, region, created_at) VALUES
  ('alpha_outfitters', 'Alpha Outfitters (synthetic)', 'us-east', '2025-01-15T00:00:00Z'),
  ('beta_books',       'Beta Books (synthetic)',       'eu-west', '2025-02-15T00:00:00Z'),
  ('gamma_gadgets',    'Gamma Gadgets (synthetic)',    'eu-central', '2025-03-15T00:00:00Z');

CREATE TEMP TABLE seed_tenant (t int PRIMARY KEY, id text NOT NULL, currency char(3) NOT NULL) ON COMMIT DROP;
INSERT INTO seed_tenant VALUES
  (1, 'alpha_outfitters', 'USD'),
  (2, 'beta_books', 'USD'),
  (3, 'gamma_gadgets', 'EUR');

INSERT INTO customers (id, tenant_id, email, full_name, country, tier, created_at)
SELECT st.t * 1000 + c,
       st.id,
       format('customer-%s@%s.example', lpad(c::text, 3, '0'), replace(st.id, '_', '-')),
       format('Synthetic Customer %s-%s', st.t, c),
       CASE WHEN c % 10 = 7 THEN NULL
            ELSE (ARRAY['US','IN','DE','BR','JP'])[c % 5 + 1] END,
       (CASE WHEN c % 6 = 0 THEN 'gold' WHEN c % 3 = 0 THEN 'silver' ELSE 'standard' END)::customer_tier,
       timestamptz '2025-06-01T00:00:00Z' + make_interval(days => c * 3 + st.t)
FROM seed_tenant st CROSS JOIN generate_series(1, 20) AS c;

INSERT INTO products (id, tenant_id, sku, name, category, unit_price, active)
SELECT st.t * 1000 + p,
       st.id,
       format('SKU-%s-%s', st.t, lpad(p::text, 3, '0')),
       format('Synthetic Product %s-%s', st.t, p),
       (ARRAY['apparel','books','electronics','home'])[p % 4 + 1],
       (p * 7 + st.t * 3)::numeric + 0.99,
       p <> 10
FROM seed_tenant st CROSS JOIN generate_series(1, 10) AS p;

INSERT INTO orders (id, tenant_id, customer_id, status, currency, placed_at)
SELECT st.t * 100000 + o,
       st.id,
       st.t * 1000 + ((o * 7) % 19) + 1,
       (CASE o % 10
          WHEN 0 THEN 'cancelled' WHEN 1 THEN 'refunded' WHEN 2 THEN 'pending'
          WHEN 3 THEN 'paid' WHEN 4 THEN 'shipped' WHEN 5 THEN 'shipped'
          ELSE 'delivered' END)::order_status,
       st.currency,
       timestamptz '2026-01-01T00:00:00Z'
         + make_interval(days => o * 3 + st.t, hours => (o * 37) % 24)
FROM seed_tenant st CROSS JOIN generate_series(1, 50) AS o;

INSERT INTO order_items (order_id, line_no, tenant_id, product_id, quantity, unit_price)
SELECT st.t * 100000 + o,
       l,
       st.id,
       st.t * 1000 + ((o + l * 3) % 9) + 1,
       1 + (o * l) % 4,
       pr.unit_price
FROM seed_tenant st
CROSS JOIN generate_series(1, 50) AS o
CROSS JOIN LATERAL generate_series(1, 1 + o % 3) AS l
JOIN products pr ON pr.id = st.t * 1000 + ((o + l * 3) % 9) + 1;

UPDATE orders o
SET total_amount = li.total
FROM (SELECT order_id, sum(quantity * unit_price) AS total FROM order_items GROUP BY order_id) li
WHERE li.order_id = o.id;

INSERT INTO refunds (id, tenant_id, order_id, amount, reason, created_at)
SELECT row_number() OVER (ORDER BY r.order_id, r.part),
       r.tenant_id, r.order_id, r.amount, r.reason, r.created_at
FROM (
  -- Full refund in one payment (order number % 20 = 1).
  SELECT o.id AS order_id, 1 AS part, o.tenant_id, o.total_amount AS amount,
         'customer_request'::text AS reason, o.placed_at + interval '10 days' AS created_at
  FROM orders o WHERE o.status = 'refunded' AND (o.id % 100000) % 20 = 1
  UNION ALL
  -- Full refund split in two payments (order number % 20 = 11).
  SELECT o.id, 1, o.tenant_id, round(o.total_amount / 2, 2), 'damaged', o.placed_at + interval '5 days'
  FROM orders o WHERE o.status = 'refunded' AND (o.id % 100000) % 20 = 11
  UNION ALL
  SELECT o.id, 2, o.tenant_id, o.total_amount - round(o.total_amount / 2, 2), 'damaged', o.placed_at + interval '12 days'
  FROM orders o WHERE o.status = 'refunded' AND (o.id % 100000) % 20 = 11
  UNION ALL
  -- Partial 25% refund with no recorded reason on some delivered orders.
  SELECT o.id, 1, o.tenant_id, round(o.total_amount * 0.25, 2), NULL, o.placed_at + interval '20 days'
  FROM orders o WHERE o.status = 'delivered' AND (o.id % 100000) % 7 = 0
) r;

COMMIT;
RESET ROLE;
ANALYZE;
