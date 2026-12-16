SELECT count(*) AS "line_items", (avg(t0."quantity"))::numeric AS "avg_quantity", max(t1."unit_price") AS "max_list_price" FROM "shop"."order_items" AS t0 LEFT JOIN "shop"."products" AS t1 ON t1."tenant_id" = t0."tenant_id" AND t1."id" = t0."product_id" AND t1."tenant_id" = $1::text WHERE t0."tenant_id" = $1::text LIMIT $2::bigint

-- parameters
-- $1 text = "alpha_outfitters"
-- $2 bigint = 1
-- columns
-- line_items integer
-- avg_quantity decimal null
-- max_list_price decimal null
