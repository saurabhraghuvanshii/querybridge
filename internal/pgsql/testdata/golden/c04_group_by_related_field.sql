SELECT t1."tier" AS "tier", count(*) AS "orders", sum(t0."total_amount") AS "revenue", (avg(t0."id"))::numeric AS "avg_id", min(t0."placed_at") AS "first_order" FROM "shop"."orders" AS t0 LEFT JOIN "shop"."customers" AS t1 ON t1."tenant_id" = t0."tenant_id" AND t1."id" = t0."customer_id" AND t1."tenant_id" = $1::text WHERE t0."tenant_id" = $1::text AND t0."status" <> $2::"shop"."order_status" GROUP BY t1."tier" HAVING (count(*) >= $3::bigint AND t1."tier" <> $4::"shop"."customer_tier") ORDER BY "revenue" DESC NULLS LAST LIMIT $5::bigint

-- parameters
-- $1 text = "alpha_outfitters"
-- $2 shop.order_status = "cancelled"
-- $3 bigint = 5
-- $4 shop.customer_tier = "silver"
-- $5 bigint = 10
-- columns
-- tier enum
-- orders integer
-- revenue decimal null
-- avg_id decimal null
-- first_order timestamptz null
