SELECT t0."id" AS "id", t0."total_amount" AS "total_amount" FROM "shop"."orders" AS t0 WHERE t0."tenant_id" = $1::text AND EXISTS (SELECT 1 FROM "shop"."refunds" AS t1 WHERE t1."tenant_id" = t0."tenant_id" AND t1."order_id" = t0."id" AND t1."tenant_id" = $1::text) ORDER BY t0."id" ASC NULLS LAST LIMIT $2::bigint

-- parameters
-- $1 text = "alpha_outfitters"
-- $2 bigint = 100
-- columns
-- id integer
-- total_amount decimal
