SELECT t0."id" AS "id", t0."email" AS "email" FROM "shop"."customers" AS t0 WHERE t0."tenant_id" = $1::text AND ((t0."tier" IN ($2::"shop"."customer_tier", $3::"shop"."customer_tier") OR t0."country" IS NULL) AND NOT COALESCE(t0."email" ILIKE $4::text ESCAPE '!', false) AND t0."full_name" LIKE $5::text ESCAPE '!' AND t0."created_at" >= $6::timestamptz AND t0."created_at" < $7::timestamptz AND t0."id" NOT IN ($8::bigint, $9::bigint, $10::bigint)) LIMIT $11::bigint

-- parameters
-- $1 text = "alpha_outfitters"
-- $2 shop.customer_tier = "gold"
-- $3 shop.customer_tier = "silver"
-- $4 text = "%!%example!_%"
-- $5 text = "An%"
-- $6 timestamptz = "2024-12-31T18:30:00Z"
-- $7 timestamptz = "2026-01-01T00:00:00Z"
-- $8 bigint = 1
-- $9 bigint = 2
-- $10 bigint = 3
-- $11 bigint = 100
-- columns
-- id integer
-- email text
