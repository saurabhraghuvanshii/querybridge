// Example: how a host application's *server* integrates with QueryBridge.
//
// Runs against a gateway started with the fake engine (QB_ENGINE=fake), e.g.
// `make up`. Every step prints what happened; any unexpected result exits 1.
//
//   npm run build
//   QB_GATEWAY_URL=http://127.0.0.1:8080 QB_API_KEY=$(cat ../../.local/dev-api-key) \
//     node examples/host-integration.mjs
//
// The key must allow tenant alpha_outfitters with scopes datasources:read,
// datasources:write, query:generate, schema:read, schema:write,
// policy:read and policy:write (query:execute optional), and must NOT allow gamma_gadgets.
import { readFile } from "node:fs/promises";
import { IR_VERSION, isApiError, QueryBridgeClient } from "../dist/src/index.js";

const baseUrl = process.env.QB_GATEWAY_URL ?? "http://127.0.0.1:8080";
const apiKey = process.env.QB_API_KEY;
if (!apiKey) {
  console.error("QB_API_KEY is required");
  process.exit(1);
}

const failures = [];
function check(label, ok, detail = "") {
  console.log(`${ok ? "PASS" : "FAIL"}  ${label}${detail ? ` — ${detail}` : ""}`);
  if (!ok) failures.push(label);
}

async function expectApiError(label, promise, code) {
  try {
    await promise;
    check(label, false, "expected an error but the call succeeded");
  } catch (err) {
    check(label, isApiError(err, code), isApiError(err) ? `${err.status} ${err.apiCode}` : String(err));
  }
}

// One SDK client per server process; one principal per end-user request.
const gateway = new QueryBridgeClient({ baseUrl, apiKey, timeoutMs: 5000 });
const alice = gateway.forPrincipal({ tenant: "alpha_outfitters", subject: "alice@example.test", roles: ["analyst"] });

const ready = await gateway.ready();
check("gateway is ready", ready.ready, JSON.stringify(ready.checks));

const me = await alice.whoami();
check("whoami reflects server-derived principal", me.tenant === "alpha_outfitters" && me.subject === "alice@example.test",
  `app=${me.application_id} engine=${me.engine} execution_enabled=${me.execution_enabled}`);
check("gateway runs the fake engine", me.engine === "fake");

const missing = ["schema:read", "schema:write", "policy:read", "policy:write"].filter((s) => !me.scopes.includes(s));
if (missing.length > 0) {
  console.error(`the key needs ${missing.join(", ")} (re-run scripts/dev-keys.sh)`);
  process.exit(1);
}

// Register the datasource. tenant_column makes the compiler restrict every
// table a query reads to the authenticated tenant.
const name = `example_shop_${Date.now()}`;
const ds = await alice.createDatasource({ name, kind: "postgresql", tenant_column: "tenant_id",
  description: "synthetic shop fixture" });
check("register tenant-scoped generation_only datasource",
  ds.mode === "generation_only" && ds.credential_ref === null && ds.tenant_column === "tenant_id", ds.id);

const page = await alice.listDatasources({ limit: 100 });
check("datasource appears in tenant list", page.items.some((d) => d.id === ds.id));

await expectApiError("generate needs a registered schema",
  alice.generate({ datasource_id: ds.id, question: "recent orders" }), "schema_not_registered");

// Schema registry: upload a snapshot (as `querybridge introspect` would
// produce from the synthetic shop fixture), curate it, read it back.
const snapshot = JSON.parse(await readFile(new URL("../../../test/integration/testdata/shop_schema.golden.json", import.meta.url), "utf8"));
const first = await alice.uploadSchemaSnapshot(ds.id, snapshot);
check("schema snapshot stored as version 1", first.created && first.snapshot.version === 1, first.snapshot.content_sha256);
const again = await alice.uploadSchemaSnapshot(ds.id, snapshot);
check("unchanged snapshot creates no new version", !again.created && again.snapshot.version === 1);
const ov = await alice.putSchemaOverrides(ds.id, { revision: 0, overrides: { resources: { "shop.customers": {
  synonyms: ["shoppers"], columns: { email: { hidden: true } } } } } });
check("overrides stored", ov.revision === 1 && ov.issues.length === 0);
const eff = await alice.getSchema(ds.id);
const customers = eff.resources.find((r) => r.id === "shop.customers");
const cols = customers?.columns.map((c) => c.name) ?? [];
check("effective schema applies overrides (email hidden, synonym added)",
  !cols.includes("email") && !!customers?.synonyms.includes("shoppers"), cols.join(","));

const gen = await alice.generate({ datasource_id: ds.id, question: "show the 10 most recent orders", options: { max_rows: 10 } });
check("generate returns qb.ir/v1 + compiled query", gen.status === "ok" && gen.ir?.version === IR_VERSION &&
  !!gen.query && gen.simulated === true && gen.schema?.snapshot_version === 1,
  gen.query ? `${gen.query.text} ${JSON.stringify(gen.query.parameters)}` : "");
check("tenant is bound as $1 from the principal",
  gen.query?.parameters[0]?.value === "alpha_outfitters" && !gen.query.text.includes("alpha_outfitters") &&
  gen.query.text.includes('"tenant_id" = $1::text'));

const clar = await alice.generate({ datasource_id: ds.id, question: "total revenue last month" });
check("ambiguous question yields clarification", clar.status === "clarification_needed",
  clar.clarification ? `${clar.clarification.question} ${clar.clarification.options.join("/")}` : "");

// The end user edits the plan; the host must revalidate the edited IR and
// use only the query the gateway returns.
const edited = { ...gen.ir, limit: 25,
  where: { op: "eq", field: { column: "status" }, value: "shipped" } };
const val = await alice.validate({ datasource_id: ds.id, ir: edited });
const limitParam = val.query?.parameters.at(-1)?.value;
check("edited IR revalidated and recompiled", val.valid === true && limitParam === 25 &&
  val.query?.parameters.some((p) => p.value === "shipped") === true, val.query?.text ?? JSON.stringify(val.issues));
const smuggled = await alice.validate({ datasource_id: ds.id, ir: { ...gen.ir, tenant_id: "beta_books" } });
check("IR with smuggled tenant rejected", smuggled.valid === false && smuggled.query === undefined &&
  smuggled.issues.some((i) => i.code === "forbidden_field"), smuggled.issues.map((i) => i.code).join(","));
const hidden = await alice.validate({ datasource_id: ds.id, ir: { version: IR_VERSION, resource: "shop.customers",
  select: [{ field: { column: "email" } }], limit: 5 } });
check("hidden column is not queryable", hidden.valid === false, hidden.issues.map((i) => i.code).join(","));
const hostile = await alice.validate({ datasource_id: ds.id, ir: { version: IR_VERSION, resource: "shop.customers",
  select: [{ field: { column: "id" } }], limit: 5,
  where: { op: "contains", field: { column: "full_name" }, value: "x' OR 1=1; --" } } });
check("hostile literal is only a bind parameter", hostile.valid === true && !hostile.query?.text.includes("OR 1=1") &&
  hostile.query?.parameters.some((p) => p.value === "%x' OR 1=1; --%") === true, hostile.query?.text ?? "");

// Access policy: analysts read orders, but not the amount. Without a policy
// every column of the tenant can be queried, and each answer says so.
check("answers without a policy carry a warning", val.warnings.some((w) => w.code === "no_policy"));
const pol = await alice.putPolicy(ds.id, { revision: 0, policy: { format: "qb.policy/v1", limits: { max_rows: 100 }, rules: [
  { id: "analysts", roles: ["analyst"], resources: { "shop.orders": { columns: ["*"], except: ["total_amount"] } } },
] } });
check("access policy stored and fits the schema", pol.revision === 1 && pol.issues.length === 0, JSON.stringify(pol.issues));
const orders = (column) => ({ version: IR_VERSION, resource: "shop.orders", select: [{ field: { column } }], limit: 5 });
const amount = await alice.validate({ datasource_id: ds.id, ir: orders("total_amount") });
check("column outside the policy is unknown to the caller", amount.valid === false && amount.query === undefined,
  amount.issues.map((i) => i.code).join(","));
const guest = gateway.forPrincipal({ tenant: "alpha_outfitters", subject: "guest" });
check("a caller without the role gets nothing",
  (await guest.validate({ datasource_id: ds.id, ir: orders("id") })).valid === false);
const reviewed = await alice.validate({ datasource_id: ds.id, ir: edited });
check("allowed plan has a plan_id", reviewed.valid && reviewed.policy?.revision === 1 && !!reviewed.plan_id, reviewed.plan_id);

// Scope is checked before mode: without query:execute the key gets
// insufficient_scope; with it, the gateway reports execution_disabled.
if (me.scopes.includes("query:execute")) {
  await expectApiError("execute is disabled in generation-only mode",
    alice.execute({ datasource_id: ds.id, ir: edited, plan_id: reviewed.plan_id }), "execution_disabled");
  await expectApiError("someone else's plan_id is refused",
    gateway.forPrincipal({ tenant: "alpha_outfitters", subject: "bob", roles: ["analyst"] })
      .execute({ datasource_id: ds.id, ir: edited, plan_id: reviewed.plan_id }), "plan_changed");
} else {
  await expectApiError("execute requires the query:execute scope",
    alice.execute({ datasource_id: ds.id, ir: edited }), "insufficient_scope");
}

const mallory = gateway.forPrincipal({ tenant: "gamma_gadgets", subject: "mallory" });
await expectApiError("tenant not bound to the key is rejected", mallory.whoami(), "tenant_not_allowed");

const anonymous = new QueryBridgeClient({ baseUrl, apiKey: `qbk_0123456789abcdef.${"A".repeat(43)}`,
  principal: { tenant: "alpha_outfitters", subject: "x" } });
await expectApiError("unknown API key is rejected", anonymous.whoami(), "unauthenticated");

// A raw fetch that tries to put the tenant in the body (the SDK never does this).
const spoof = await fetch(`${baseUrl}/v1/datasources`, {
  method: "POST",
  headers: { Authorization: `Bearer ${apiKey}`, "QB-Tenant": "alpha_outfitters", "QB-Subject": "alice",
    "Content-Type": "application/json" },
  body: JSON.stringify({ name: `${name}_x`, kind: "postgresql", tenant_id: "beta_books" }),
});
const spoofBody = await spoof.json();
check("tenant_id in request body is rejected", spoof.status === 400 && spoofBody.error?.code === "forbidden_field");

console.log(failures.length === 0 ? "\nhost integration: ALL STEPS PASSED" : `\nhost integration: ${failures.length} FAILED`);
process.exitCode = failures.length === 0 ? 0 : 1;
