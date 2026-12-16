SELECT t0."id" AS "id", t0."status" AS "status", t0."total_amount" AS "total" FROM "shop"."orders" AS t0 WHERE t0."tenant_id" = $1::text AND t0."status" = $2::"shop"."order_status" ORDER BY t0."placed_at" DESC NULLS LAST LIMIT $3::bigint

-- parameters
-- $1 text = "alpha_outfitters"
-- $2 shop.order_status = "paid"
-- $3 bigint = 50
-- columns
-- id integer
-- status enum
-- total decimal
