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
// datasources:write and query:generate (query:execute, schema:read and
// schema:write optional), and must NOT allow gamma_gadgets.
import { isApiError, QueryBridgeClient } from "../dist/src/index.js";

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

const name = `example_shop_${Date.now()}`;
const ds = await alice.createDatasource({ name, kind: "postgresql", description: "synthetic shop fixture" });
check("register generation_only datasource", ds.mode === "generation_only" && ds.credential_ref === null, ds.id);

const page = await alice.listDatasources({ limit: 100 });
check("datasource appears in tenant list", page.items.some((d) => d.id === ds.id));

const gen = await alice.generate({ datasource_id: ds.id, question: "show the 10 most recent orders", options: { max_rows: 10 } });
check("generate returns IR + parameterized query", gen.status === "ok" && !!gen.query && gen.simulated === true,
  gen.query ? `${gen.query.text} ${JSON.stringify(gen.query.parameters)}` : "");
check("tenant is bound as a parameter from the principal",
  gen.query?.parameters[0]?.value === "alpha_outfitters" && !gen.query.text.includes("alpha_outfitters"));

const clar = await alice.generate({ datasource_id: ds.id, question: "total revenue last month" });
check("ambiguous question yields clarification", clar.status === "clarification_needed",
  clar.clarification ? `${clar.clarification.question} ${clar.clarification.options.join("/")}` : "");

// The end user edits a filter; the host must revalidate the edited IR.
const edited = { ...gen.ir, limit: 25 };
const val = await alice.validate({ datasource_id: ds.id, ir: edited });
check("edited IR revalidated", val.valid === true, `limit=${val.query?.parameters[1]?.value}`);
const bad = await alice.validate({ datasource_id: ds.id, ir: { ...gen.ir, tenant_id: "beta_books" } });
check("IR with smuggled tenant rejected", bad.valid === false, bad.issues.map((i) => i.code).join(","));

// Scope is checked before mode: without query:execute the key gets
// insufficient_scope; with it, the gateway reports execution_disabled.
if (me.scopes.includes("query:execute")) {
  await expectApiError("execute is disabled in generation-only mode",
    alice.execute({ datasource_id: ds.id, ir: edited }), "execution_disabled");
} else {
  await expectApiError("execute requires the query:execute scope",
    alice.execute({ datasource_id: ds.id, ir: edited }), "insufficient_scope");
}

// Schema registry (phase 03): upload a snapshot (as `querybridge introspect`
// would produce), curate it with overrides, and read the effective schema.
if (me.scopes.includes("schema:write") && me.scopes.includes("schema:read")) {
  const col = (name, type, category, nullable = false) => ({ name, position: 0, type, category, array: false,
    nullable, has_default: false, generated: false, description: "" });
  const snapshot = {
    format: "qb.schema/v1", enums: [], relationships: [], warnings: [],
    resources: [{ schema: "shop", name: "customers", kind: "table", description: "People who buy.",
      columns: [col("id", "bigint", "integer"), col("email", "text", "text"), col("country", "character(2)", "text", true)],
      primary_key: { name: "customers_pkey", columns: ["id"] }, unique_keys: [], checks: [], indexes: [] }],
  };
  const first = await alice.uploadSchemaSnapshot(ds.id, snapshot);
  check("schema snapshot stored as version 1", first.created && first.snapshot.version === 1, first.snapshot.content_sha256);
  const again = await alice.uploadSchemaSnapshot(ds.id, snapshot);
  check("unchanged snapshot creates no new version", !again.created && again.snapshot.version === 1);
  const ov = await alice.putSchemaOverrides(ds.id, { revision: 0, overrides: { resources: { "shop.customers": {
    synonyms: ["shoppers"], columns: { email: { hidden: true } } } } } });
  check("overrides stored", ov.revision === 1 && ov.issues.length === 0);
  const eff = await alice.getSchema(ds.id);
  const cols = eff.resources[0]?.columns.map((c) => c.name) ?? [];
  check("effective schema applies overrides (email hidden, synonym added)",
    !cols.includes("email") && eff.resources[0]?.synonyms.includes("shoppers"), cols.join(","));
} else {
  console.log("SKIP  schema registry steps (key lacks schema:read/schema:write)");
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
