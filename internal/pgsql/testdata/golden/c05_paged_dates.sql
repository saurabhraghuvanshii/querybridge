SELECT t0."id" AS "id", t0."amount" AS "amount", t0."reason" AS "reason" FROM "shop"."refunds" AS t0 WHERE t0."tenant_id" = $1::text AND (t0."created_at" >= $2::timestamptz AND t0."created_at" < $3::timestamptz AND t0."reason" IS NULL) ORDER BY t0."id" ASC NULLS LAST LIMIT $4::bigint OFFSET $5::bigint

-- parameters
-- $1 text = "alpha_outfitters"
-- $2 timestamptz = "2026-01-01T00:00:00Z"
-- $3 timestamptz = "2026-03-01T00:00:00Z"
-- $4 bigint = 5
-- $5 bigint = 2
-- columns
-- id integer
-- amount decimal
-- reason text null
