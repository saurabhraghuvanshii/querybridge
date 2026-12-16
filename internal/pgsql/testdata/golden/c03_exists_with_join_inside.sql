SELECT t0."sku" AS "sku" FROM "shop"."products" AS t0 WHERE t0."tenant_id" = $1::text AND EXISTS (SELECT 1 FROM "shop"."order_items" AS t1 LEFT JOIN "shop"."orders" AS t2 ON t2."tenant_id" = t1."tenant_id" AND t2."id" = t1."order_id" AND t2."tenant_id" = $1::text WHERE t1."tenant_id" = t0."tenant_id" AND t1."product_id" = t0."id" AND t1."tenant_id" = $1::text AND t2."status" = $2::"shop"."order_status") ORDER BY t0."sku" ASC NULLS LAST LIMIT $3::bigint

-- parameters
-- $1 text = "alpha_outfitters"
-- $2 shop.order_status = "refunded"
-- $3 bigint = 100
-- columns
-- sku text
