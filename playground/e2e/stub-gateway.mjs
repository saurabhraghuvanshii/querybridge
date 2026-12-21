// A stand-in for the gateway, for what the real one cannot do yet or on
// demand: execution, live (not simulated) answers, errors and slow answers.
//
//   node e2e/stub-gateway.mjs <port>
//
// The question chooses the plan, `limit` chooses what validation does, and
// PUT /stub changes settings. GET /stub returns what was received.
import { createServer } from "node:http";
import { pathToFileURL } from "node:url";

const DATASOURCE = { id: "ds_stub", name: "stub_shop", kind: "postgresql", mode: "execution" };
const REL = "shop.orders.orders_customer_fkey";
const SCHEMA_REF = {
  snapshot_version: 3,
  snapshot_sha256: "a".repeat(64),
  overrides_revision: 1,
  effective_sha256: "b".repeat(64),
};
const POLICY_REF = { revision: 2, sha256: "c".repeat(64) };
const DEFAULTS = {
  execution_enabled: true,
  scopes: ["query:execute"],
  simulated: false,
  execute: "ok",
};

const caps = (sort) => ({ filter: true, sort, aggregations: ["count"] });
const column = (name, category, extra = {}) => ({
  name,
  category,
  position: 1,
  type: category,
  array: false,
  nullable: false,
  has_default: false,
  generated: false,
  description: "",
  description_source: "database",
  synonyms: [],
  capabilities: caps(category !== "json"),
  ...extra,
});

const SCHEMA = {
  datasource_id: DATASOURCE.id,
  format: "qb.schema/v1",
  ...SCHEMA_REF,
  policy: POLICY_REF,
  enums: [
    { id: "shop.status", schema: "shop", name: "status", values: ["pending", "paid", "shipped"] },
  ],
  resources: [
    {
      id: "shop.orders",
      schema: "shop",
      name: "orders",
      kind: "table",
      description: "Customer orders. <img src=x onerror=alert(1)>",
      description_source: "database",
      synonyms: [],
      columns: [
        column("id", "integer"),
        column("status", "enum", { enum: "shop.status" }),
        column("total", "decimal"),
        column("note", "text", { nullable: true }),
        column("placed_at", "timestamptz"),
        column("due_on", "date"),
        column("gift", "boolean"),
        column("extra", "json"),
      ],
      primary_key: { name: "orders_pkey", columns: ["id"] },
      unique_keys: [],
      checks: [],
      indexes: [],
    },
  ],
  relationships: [],
  issues: [],
};

const field = (column) => ({ column });
const PLAN = {
  version: "qb.ir/v1",
  resource: "shop.orders",
  select: [{ field: field("id") }, { field: field("total") }],
  limit: 50,
};
const NESTED = {
  ...PLAN,
  where: {
    op: "and",
    args: [
      { op: "eq", field: field("status"), value: "paid" },
      {
        op: "or",
        args: [
          { op: "gte", field: field("total"), value: "99.990" },
          { op: "contains", field: field("note"), value: "gift", case_sensitive: false },
        ],
      },
      { op: "gte", field: field("placed_at"), value: { relative: { unit: "day", amount: -30 } } },
      { op: "eq", field: { via: [{ relationship: REL }], column: "tier" }, value: "gold" },
      { op: "not", arg: { op: "exists", path: [{ relationship: REL, direction: "reverse" }] } },
    ],
  },
  order_by: [{ field: field("placed_at"), direction: "desc", nulls: "last" }],
};
const HUGE = { ...PLAN, where: { op: "eq", field: field("id"), value: "@huge" } };

const compile = (ir) => ({
  dialect: "postgresql",
  text: `SELECT t0."id" AS "id", t0."total" AS "total" FROM "shop"."orders" AS t0 WHERE t0."tenant_id" = $1::text LIMIT $2::bigint`,
  parameters: [
    { position: 1, type: "text", value: "alpha_outfitters" },
    { position: 2, type: "bigint", value: ir.limit },
  ],
  columns: [
    { name: "id", category: "integer", array: false, nullable: false },
    { name: "total", category: "decimal", array: false, nullable: true },
  ],
});

const refs = { schema: SCHEMA_REF, policy: POLICY_REF };

export function startStub(port) {
  let settings = { ...DEFAULTS };
  let received = [];
  let revision = 1;
  const planId = (ir) => `plan-${revision}-${ir.limit}`;

  const server = createServer(async (req, res) => {
    let text = "";
    for await (const chunk of req) text += chunk;
    const body = text ? JSON.parse(text) : undefined;
    const send = (status, value) => {
      res.writeHead(status, { "Content-Type": "application/json", "X-Request-Id": "req-stub" });
      // Numbers beyond 2^53 cannot be written by JSON.stringify.
      res.end(JSON.stringify(value).replaceAll('"@huge"', "9007199254740993"));
    };
    const error = (status, code, message, details = []) =>
      send(status, { error: { code, message, request_id: "req-stub", details } });
    const path = req.url.split("?")[0];

    if (path === "/stub") {
      if (req.method === "PUT") {
        settings = { ...DEFAULTS, ...body };
        received = [];
        revision = 1;
      }
      return send(200, { received });
    }
    received.push({
      path,
      body,
      tenant: req.headers["qb-tenant"],
      subject: req.headers["qb-subject"],
      roles: req.headers["qb-roles"],
      authorization: req.headers.authorization,
    });

    switch (path) {
      case "/v1/whoami":
        return send(200, {
          application_id: "stub",
          key_id: "0123456789abcdef",
          tenant: req.headers["qb-tenant"],
          subject: req.headers["qb-subject"],
          roles: [],
          api_version: "1",
          engine: "model",
          scopes: settings.scopes,
          execution_enabled: settings.execution_enabled,
        });
      case "/v1/datasources":
        return send(200, { items: [DATASOURCE], next_cursor: null });
      case `/v1/datasources/${DATASOURCE.id}/schema`:
        return send(200, SCHEMA);
      case "/v1/queries/generate": {
        const q = body.question;
        if (q.includes("slow")) await sleep(1500);
        if (q.includes("broken")) {
          return error(502, "generation_failed", "the model gave no usable answer");
        }
        if (q.includes("revenue") && !q.endsWith("(EUR)")) {
          return send(200, {
            status: "clarification_needed",
            mode: "generation_only",
            datasource_id: DATASOURCE.id,
            engine: "model",
            simulated: settings.simulated,
            clarification: { question: "Which currency?", options: ["USD", "EUR"] },
            warnings: [],
          });
        }
        const ir = q.includes("nested") ? NESTED : q.includes("huge") ? HUGE : PLAN;
        return send(200, {
          status: "ok",
          mode: "generation_only",
          datasource_id: DATASOURCE.id,
          engine: "model",
          simulated: settings.simulated,
          ir,
          query: compile(ir),
          plan_id: planId(ir),
          warnings: [{ code: "rows_restricted", message: "the access policy limits which rows" }],
          generation: {
            provider: "stub",
            model: "stub-model-1",
            prompt_version: "intent/v3",
            calls: 1,
            repairs: 0,
          },
          ...refs,
        });
      }
      case "/v1/queries/validate": {
        const { ir } = body;
        // limit 111 is slow, 503 is an outage, and the text "bad" is refused.
        if (ir.limit === 111) await sleep(1500);
        if (ir.limit === 503) return error(503, "service_unavailable", "try again later");
        const issues = [];
        if (!Number.isInteger(ir.limit)) {
          issues.push({ path: "/limit", code: "invalid_type", message: "must be an integer" });
        }
        findBad(ir.where, "/where", issues);
        if (ir.limit === 400) {
          issues.push({ path: "", code: "policy_limit_exceeded", message: "too many resources" });
        }
        const valid = issues.length === 0;
        return send(200, {
          valid,
          datasource_id: DATASOURCE.id,
          issues,
          warnings: [],
          ...(valid && { ir, query: compile(ir), plan_id: planId(ir) }),
          ...refs,
        });
      }
      case "/v1/queries/execute": {
        const { ir, plan_id } = body;
        if (settings.execute === "slow") await sleep(1500);
        if (settings.execute === "changed" && revision === 1) revision = 2;
        if (settings.execute === "failed") {
          return error(504, "execution_timeout", "the query took too long");
        }
        if (plan_id !== planId(ir)) return error(409, "plan_changed", "validate it again");
        const query = compile(ir);
        return send(200, {
          status: "ok",
          datasource_id: DATASOURCE.id,
          plan_id: settings.execute === "other_plan" ? "plan-other" : plan_id,
          ir,
          query,
          columns: query.columns,
          rows:
            settings.execute === "empty"
              ? []
              : [
                  ["9007199254740993", "120.50"],
                  ["2", null],
                ],
          row_count: settings.execute === "empty" ? 0 : 2,
          truncated: settings.execute === "truncated",
          duration_ms: 12.4,
          warnings: [],
          ...refs,
        });
      }
      default:
        return error(404, "not_found", "no such endpoint");
    }
  });
  return new Promise((resolve) => {
    server.listen(port, "127.0.0.1", () => resolve(server));
  });
}

function findBad(p, path, issues) {
  if (!p) return;
  if (p.value === "bad") {
    issues.push({ path: `${path}/value`, code: "invalid_value", message: "that value is refused" });
  }
  p.args?.forEach((a, i) => {
    findBad(a, `${path}/args/${i}`, issues);
  });
}

const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

if (import.meta.url === pathToFileURL(process.argv[1] ?? "").href) {
  await startStub(Number(process.argv[2]));
}
