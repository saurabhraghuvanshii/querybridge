SELECT t0."sku" AS "sku", t0."unit_price" AS "unit_price" FROM "shop"."products" AS t0 WHERE t0."tenant_id" = $1::text AND (t0."unit_price" >= $2::numeric AND t0."unit_price" <= $3::numeric AND t0."unit_price" <> $4::numeric AND t0."category" IN ($5::text, $6::text)) ORDER BY t0."unit_price" DESC NULLS LAST LIMIT $7::bigint

-- parameters
-- $1 text = "alpha_outfitters"
-- $2 numeric = "10"
-- $3 numeric = "99.990"
-- $4 numeric = "0.00"
-- $5 text = "Outerwear"
-- $6 text = "Footwear"
-- $7 bigint = 1000
-- columns
-- sku text
-- unit_price decimal
