SELECT t0."id" AS "id", t0."sku" AS "sku", t0."name" AS "name" FROM "shop"."products" AS t0 WHERE t0."tenant_id" = $1::text AND t0."active" = $2::boolean ORDER BY t0."id" ASC NULLS LAST LIMIT $3::bigint OFFSET $4::bigint

-- parameters
-- $1 text = "alpha_outfitters"
-- $2 boolean = true
-- $3 bigint = 50
-- $4 bigint = 100
-- columns
-- id integer
-- sku text
-- name text
