SELECT t0."id" AS "id", t1."full_name" AS "customer_name", t1."tier" AS "customer_tier" FROM "shop"."orders" AS t0 LEFT JOIN "shop"."customers" AS t1 ON t1."tenant_id" = t0."tenant_id" AND t1."id" = t0."customer_id" AND t1."tenant_id" = $1::text WHERE t0."tenant_id" = $1::text AND t1."tier" = $2::"shop"."customer_tier" ORDER BY "customer_name" ASC NULLS FIRST LIMIT $3::bigint

-- parameters
-- $1 text = "alpha_outfitters"
-- $2 shop.customer_tier = "gold"
-- $3 bigint = 25
-- columns
-- id integer
-- customer_name text
-- customer_tier enum
