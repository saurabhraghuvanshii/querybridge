SELECT date_trunc('month', t0."placed_at", $2::text) AS "month", t0."currency" AS "currency", count(*) AS "orders", sum(t0."total_amount") AS "revenue", count(DISTINCT t0."customer_id") AS "customers" FROM "shop"."orders" AS t0 WHERE t0."tenant_id" = $1::text AND t0."status" <> $3::"shop"."order_status" GROUP BY date_trunc('month', t0."placed_at", $2::text), t0."currency" HAVING sum(t0."total_amount") > $4::numeric ORDER BY "month" ASC NULLS LAST, "revenue" DESC NULLS LAST LIMIT $5::bigint

-- parameters
-- $1 text = "alpha_outfitters"
-- $2 text = "Europe/Berlin"
-- $3 shop.order_status = "cancelled"
-- $4 numeric = "1000.00"
-- $5 bigint = 120
-- columns
-- month timestamptz
-- currency text
-- orders integer
-- revenue decimal null
-- customers integer
