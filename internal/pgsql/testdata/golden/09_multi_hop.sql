SELECT t0."order_id" AS "order_id", t0."line_no" AS "line_no", t1."name" AS "product", t3."email" AS "customer_email" FROM "shop"."order_items" AS t0 LEFT JOIN "shop"."products" AS t1 ON t1."tenant_id" = t0."tenant_id" AND t1."id" = t0."product_id" AND t1."tenant_id" = $1::text LEFT JOIN "shop"."orders" AS t2 ON t2."tenant_id" = t0."tenant_id" AND t2."id" = t0."order_id" AND t2."tenant_id" = $1::text LEFT JOIN "shop"."customers" AS t3 ON t3."tenant_id" = t2."tenant_id" AND t3."id" = t2."customer_id" AND t3."tenant_id" = $1::text WHERE t0."tenant_id" = $1::text AND t3."email" ILIKE $2::text ESCAPE '!' LIMIT $3::bigint

-- parameters
-- $1 text = "alpha_outfitters"
-- $2 text = "%.test"
-- $3 bigint = 10
-- columns
-- order_id integer
-- line_no integer
-- product text
-- customer_email text
