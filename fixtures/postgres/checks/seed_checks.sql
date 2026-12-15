-- Seed verification for shop_fixture. Every assertion raises on mismatch, so
-- psql -v ON_ERROR_STOP=1 exits non-zero if the fixture drifts. Expected
-- values are derived from the deterministic generator in 04_shop_seed.sql.
\set ON_ERROR_STOP on

CREATE OR REPLACE FUNCTION pg_temp.expect(label text, actual numeric, expected numeric)
RETURNS void LANGUAGE plpgsql AS $$
BEGIN
  IF actual IS DISTINCT FROM expected THEN
    RAISE EXCEPTION 'seed check failed: % = %, expected %', label, actual, expected;
  END IF;
  RAISE NOTICE 'ok: % = %', label, actual;
END $$;

SELECT pg_temp.expect('tenants',            (SELECT count(*) FROM shop.tenants), 3);
SELECT pg_temp.expect('customers',          (SELECT count(*) FROM shop.customers), 60);
SELECT pg_temp.expect('products',           (SELECT count(*) FROM shop.products), 30);
SELECT pg_temp.expect('orders',             (SELECT count(*) FROM shop.orders), 150);
SELECT pg_temp.expect('order_items',        (SELECT count(*) FROM shop.order_items), 303);
SELECT pg_temp.expect('refunds',            (SELECT count(*) FROM shop.refunds), 30);
SELECT pg_temp.expect('sum(order total)',   (SELECT sum(total_amount) FROM shop.orders), 31450.92);
SELECT pg_temp.expect('sum(refund amount)', (SELECT sum(amount) FROM shop.refunds), 5122.95);
SELECT pg_temp.expect('alpha revenue excl. cancelled',
  (SELECT sum(total_amount) FROM shop.orders WHERE tenant_id = 'alpha_outfitters' AND status <> 'cancelled'), 8859.83);
SELECT pg_temp.expect('gamma refunds',
  (SELECT sum(amount) FROM shop.refunds WHERE tenant_id = 'gamma_gadgets'), 1814.15);

-- Edge cases later phases depend on.
SELECT pg_temp.expect('customers with NULL country', (SELECT count(*) FROM shop.customers WHERE country IS NULL), 6);
SELECT pg_temp.expect('customers without orders',
  (SELECT count(*) FROM shop.customers c WHERE NOT EXISTS (SELECT 1 FROM shop.orders o WHERE o.customer_id = c.id)), 3);
SELECT pg_temp.expect('products never ordered',
  (SELECT count(*) FROM shop.products p WHERE NOT EXISTS (SELECT 1 FROM shop.order_items i WHERE i.product_id = p.id)), 3);
SELECT pg_temp.expect('orders with multiple refunds',
  (SELECT count(*) FROM (SELECT order_id FROM shop.refunds GROUP BY order_id HAVING count(*) > 1) x), 6);
SELECT pg_temp.expect('distinct currencies', (SELECT count(DISTINCT currency) FROM shop.orders), 2);

-- Integrity invariants.
SELECT pg_temp.expect('order totals match lines',
  (SELECT count(*) FROM shop.orders o
   WHERE o.total_amount <> (SELECT sum(quantity * unit_price) FROM shop.order_items i WHERE i.order_id = o.id)), 0);
SELECT pg_temp.expect('refunds exceeding order total',
  (SELECT count(*) FROM (SELECT r.order_id, sum(r.amount) AS s, max(o.total_amount) AS t
                         FROM shop.refunds r JOIN shop.orders o ON o.id = r.order_id
                         GROUP BY r.order_id) x WHERE s > t), 0);
SELECT pg_temp.expect('refunded orders fully refunded',
  (SELECT count(*) FROM shop.orders o WHERE o.status = 'refunded'
     AND o.total_amount <> (SELECT coalesce(sum(amount), 0) FROM shop.refunds r WHERE r.order_id = o.id)), 0);
SELECT pg_temp.expect('cross-tenant order_items',
  (SELECT count(*) FROM shop.order_items i JOIN shop.products p ON p.id = i.product_id
   WHERE p.tenant_id <> i.tenant_id), 0);
SELECT pg_temp.expect('non-.example emails',
  (SELECT count(*) FROM shop.customers WHERE email NOT LIKE '%.example'), 0);

-- Structural tenant isolation: a cross-tenant reference must be rejected.
DO $$
BEGIN
  BEGIN
    INSERT INTO shop.orders (id, tenant_id, customer_id, status, placed_at)
    VALUES (999999, 'beta_books', 1001, 'pending', '2026-01-01T00:00:00Z'); -- 1001 belongs to alpha
    RAISE EXCEPTION 'seed check failed: cross-tenant order insert was accepted';
  EXCEPTION WHEN foreign_key_violation THEN
    RAISE NOTICE 'ok: cross-tenant foreign key rejected';
  END;
END $$;

-- Least privilege: qb_readonly holds SELECT only and no write privileges.
SELECT pg_temp.expect('qb_readonly write privileges',
  (SELECT count(*) FROM information_schema.role_table_grants
   WHERE grantee = 'qb_readonly' AND privilege_type <> 'SELECT'), 0);
SELECT pg_temp.expect('qb_readonly can connect to metadata db',
  has_database_privilege('qb_readonly', 'querybridge_meta', 'CONNECT')::int, 0);
