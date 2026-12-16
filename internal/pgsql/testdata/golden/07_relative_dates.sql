SELECT t0."id" AS "id", t0."placed_at" AS "placed_at" FROM "shop"."orders" AS t0 WHERE t0."tenant_id" = $1::text AND (t0."placed_at" >= $2::timestamptz AND t0."placed_at" < $3::timestamptz) ORDER BY t0."placed_at" DESC NULLS LAST, t0."id" ASC NULLS LAST LIMIT $4::bigint

-- parameters
-- $1 text = "alpha_outfitters"
-- $2 timestamptz = "2026-02-13T05:00:00Z"
-- $3 timestamptz = "2026-03-15T04:00:00Z"
-- $4 bigint = 200
-- columns
-- id integer
-- placed_at timestamptz
