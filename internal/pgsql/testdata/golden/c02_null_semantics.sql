SELECT t0."id" AS "id", t0."country" AS "country" FROM "shop"."customers" AS t0 WHERE t0."tenant_id" = $1::text AND (NOT COALESCE(t0."country" IN ($2::text, $3::text, $4::text, $5::text), false) OR (t0."country" <> $6::text AND t0."tier" = $7::"shop"."customer_tier")) ORDER BY t0."country" DESC NULLS FIRST, t0."id" ASC NULLS LAST LIMIT $8::bigint

-- parameters
-- $1 text = "alpha_outfitters"
-- $2 text = "US"
-- $3 text = "IN"
-- $4 text = "DE"
-- $5 text = "BR"
-- $6 text = "JP"
-- $7 shop.customer_tier = "gold"
-- $8 bigint = 100
-- columns
-- id integer
-- country text null
