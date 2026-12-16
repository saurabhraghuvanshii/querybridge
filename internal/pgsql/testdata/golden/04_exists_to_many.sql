SELECT t0."id" AS "id", t0."full_name" AS "full_name" FROM "shop"."customers" AS t0 WHERE t0."tenant_id" = $1::text AND (EXISTS (SELECT 1 FROM "shop"."orders" AS t1 WHERE t1."tenant_id" = t0."tenant_id" AND t1."customer_id" = t0."id" AND t1."tenant_id" = $1::text AND t1."status" = $2::"shop"."order_status") AND NOT COALESCE(EXISTS (SELECT 1 FROM "shop"."orders" AS t2 JOIN "shop"."refunds" AS t3 ON t3."tenant_id" = t2."tenant_id" AND t3."order_id" = t2."id" AND t3."tenant_id" = $1::text WHERE t2."tenant_id" = t0."tenant_id" AND t2."customer_id" = t0."id" AND t2."tenant_id" = $1::text AND t3."amount" > $3::numeric), false)) LIMIT $4::bigint

-- parameters
-- $1 text = "alpha_outfitters"
-- $2 shop.order_status = "refunded"
-- $3 numeric = "500.00"
-- $4 bigint = 20
-- columns
-- id integer
-- full_name text
