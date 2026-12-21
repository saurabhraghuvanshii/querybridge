// Registers the synthetic shop for the playground's demo users: a datasource,
// its schema and an access policy, for both demo tenants. Safe to repeat.
//
//   make playground-setup      (after `make up`)
//
// Uses QB_GATEWAY_URL and QB_API_KEY or QB_API_KEY_FILE like the playground,
// but needs a key with the write scopes, such as the local dev key.
import { readFile } from "node:fs/promises";
import { isDeepStrictEqual } from "node:util";
import { QueryBridgeClient } from "@querybridge/sdk";

const file = (path) => new URL(path, import.meta.url);

// Column names in alphabetical order, as the gateway returns them.
const POLICY = {
  format: "qb.policy/v1",
  description: "Playground demo users",
  limits: { max_rows: 500 },
  rules: [
    {
      id: "analysts",
      roles: ["analyst"],
      resources: {
        "shop.customers": { columns: ["*"], except: ["email"] },
        "shop.orders": { columns: ["*"] },
        "shop.order_items": { columns: ["*"] },
        "shop.products": { columns: ["*"] },
        "shop.refunds": { columns: ["*"] },
      },
    },
    {
      id: "support-sees-open-orders",
      roles: ["support"],
      resources: {
        "shop.customers": { columns: ["full_name", "id", "tier"] },
        "shop.orders": {
          columns: ["customer_id", "id", "placed_at", "status"],
          rows: { op: "in", field: { column: "status" }, values: ["pending", "paid", "shipped"] },
        },
      },
    },
  ],
};

const apiKey =
  process.env.QB_API_KEY ??
  (await readFile(process.env.QB_API_KEY_FILE ?? file("../../.local/dev-api-key"), "utf8")).trim();
const baseUrl = process.env.QB_GATEWAY_URL ?? "http://127.0.0.1:8080";
const gateway = new QueryBridgeClient({ baseUrl, apiKey });
const snapshot = JSON.parse(
  await readFile(file("../../test/integration/testdata/shop_schema.golden.json"), "utf8"),
);

for (const tenant of ["alpha_outfitters", "beta_books"]) {
  const qb = gateway.forPrincipal({ tenant, subject: "playground-setup" });
  // The mode of a datasource cannot be changed, so there is one for each.
  const run = (await qb.whoami()).execution_enabled;
  const name = run ? "playground_shop_run" : "playground_shop";
  const { items } = await qb.listDatasources({ limit: 100 });
  const ds =
    items.find((d) => d.name === name) ??
    (await qb.createDatasource({
      name,
      kind: "postgresql",
      ...(run && {
        mode: "execution",
        credential_ref: `env:QB_DSN_${tenant.toUpperCase()}__SHOP`,
      }),
      tenant_column: "tenant_id",
      description: "Synthetic shop for the playground",
    }));
  await qb.uploadSchemaSnapshot(ds.id, snapshot);
  let policy = await qb.getPolicy(ds.id);
  if (!isDeepStrictEqual(policy.policy, POLICY)) {
    policy = await qb.putPolicy(ds.id, { revision: policy.revision, policy: POLICY });
  }
  if (policy.issues.length > 0) {
    throw new Error(`the policy does not fit: ${JSON.stringify(policy.issues)}`);
  }
  console.log(`${tenant}: ${name} is ${ds.id}, policy revision ${policy.revision}`);
}
