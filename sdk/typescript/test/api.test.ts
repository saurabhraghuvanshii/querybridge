import assert from "node:assert/strict";
import { describe, it } from "node:test";

import {
  ApiError,
  ConfigError,
  type FetchLike,
  HttpError,
  InvalidResponseError,
  type IR,
  IR_VERSION,
  isApiError,
  QueryBridgeClient,
  TimeoutError,
} from "../src/index.js";

const KEY = `qbk_0123456789abcdef.${"A".repeat(43)}`;
const DS = "ds_0123456789abcdef0123456789abcdef";
const JSON_CT = { "content-type": "application/json; charset=utf-8", "x-request-id": "req-9" };

interface Captured {
  url: string;
  method: string;
  headers: Record<string, string>;
  body: unknown;
}

function fake(status: number, body: unknown, headers: Record<string, string> = JSON_CT) {
  const calls: Captured[] = [];
  const fetch: FetchLike = async (url, init) => {
    calls.push({
      url,
      method: String(init.method),
      headers: { ...(init.headers as Record<string, string>) },
      body: init.body === undefined ? undefined : JSON.parse(String(init.body)),
    });
    return new Response(typeof body === "string" ? body : JSON.stringify(body), {
      status,
      headers,
    });
  };
  return { fetch, calls };
}

const alice = { tenant: "alpha_outfitters", subject: "user-42", roles: ["support"] };

function client(fetch: FetchLike) {
  return new QueryBridgeClient({
    baseUrl: "http://gw.test",
    apiKey: KEY,
    principal: alice,
    fetch,
  });
}

const envelope = (code: string, details: unknown[] = []) => ({
  error: { code, message: "nope", request_id: "req-err", details },
});

describe("authenticated configuration", () => {
  it("requires an API key and a principal for /v1 calls", async () => {
    const { fetch, calls } = fake(200, {});
    await assert.rejects(
      new QueryBridgeClient({ baseUrl: "http://gw.test", fetch, principal: alice }).whoami(),
      ConfigError,
    );
    await assert.rejects(
      new QueryBridgeClient({ baseUrl: "http://gw.test", fetch, apiKey: KEY }).whoami(),
      ConfigError,
    );
    assert.equal(calls.length, 0, "no request may be sent without identity");
  });

  const badOptions: [string, Record<string, unknown>][] = [
    ["malformed key", { apiKey: "sk-123" }],
    ["bad tenant", { apiKey: KEY, principal: { tenant: "Alpha Inc", subject: "u" } }],
    [
      "header injection in subject",
      {
        apiKey: KEY,
        principal: { tenant: "alpha_outfitters", subject: "u\r\nQB-Tenant: beta_books" },
      },
    ],
    [
      "bad role",
      { apiKey: KEY, principal: { tenant: "alpha_outfitters", subject: "u", roles: ["Admin"] } },
    ],
    [
      "too many roles",
      {
        apiKey: KEY,
        principal: {
          tenant: "alpha_outfitters",
          subject: "u",
          roles: Array.from({ length: 33 }, (_, i) => `r${i}`),
        },
      },
    ],
  ];
  for (const [name, opts] of badOptions) {
    it(`rejects ${name}`, () => {
      assert.throws(
        () => new QueryBridgeClient({ baseUrl: "http://gw.test", ...opts } as never),
        ConfigError,
      );
    });
  }

  it("refuses to hold an API key in a browser-like environment", () => {
    const g = globalThis as Record<string, unknown>;
    g.window = {};
    g.document = {};
    try {
      assert.throws(
        () => new QueryBridgeClient({ baseUrl: "http://gw.test", apiKey: KEY }),
        ConfigError,
      );
      // Health checks without a key remain possible.
      assert.doesNotThrow(() => new QueryBridgeClient({ baseUrl: "http://gw.test" }));
    } finally {
      delete g.window;
      delete g.document;
    }
  });

  it("forPrincipal returns an independent client", async () => {
    const { fetch, calls } = fake(200, {
      application_id: "a",
      tenant: "beta_books",
      subject: "bob",
    });
    const base = client(fetch);
    const bob = base.forPrincipal({ tenant: "beta_books", subject: "bob" });
    await bob.whoami();
    assert.equal(calls[0]?.headers["QB-Tenant"], "beta_books");
    assert.equal(calls[0]?.headers["QB-Subject"], "bob");
    assert.equal(calls[0]?.headers["QB-Roles"], undefined);
    assert.equal(base.principal?.tenant, "alpha_outfitters");
    assert.throws(() => base.forPrincipal({ tenant: "x", subject: "bob" }), ConfigError);
  });
});

describe("requests", () => {
  it("sends identity only in headers, never in the body", async () => {
    const { fetch, calls } = fake(201, {
      id: DS,
      tenant_id: "alpha_outfitters",
      name: "shop",
      mode: "generation_only",
    });
    const ds = await client(fetch).createDatasource({ name: "shop", kind: "postgresql" });
    assert.equal(ds.id, DS);
    const c = calls[0];
    assert.equal(c?.method, "POST");
    assert.equal(c?.url, "http://gw.test/v1/datasources");
    assert.equal(c?.headers.Authorization, `Bearer ${KEY}`);
    assert.equal(c?.headers["QB-Tenant"], "alpha_outfitters");
    assert.equal(c?.headers["QB-Subject"], "user-42");
    assert.equal(c?.headers["QB-Roles"], "support");
    assert.equal(c?.headers["QB-API-Version"], "1");
    assert.equal(c?.headers["Content-Type"], "application/json");
    assert.deepEqual(c?.body, { name: "shop", kind: "postgresql" });
  });

  it("does not send credentials to unauthenticated endpoints", async () => {
    const { fetch, calls } = fake(200, { status: "ok", service: "s", version: "v" });
    await client(fetch).health();
    assert.equal(calls[0]?.headers.Authorization, undefined);
  });

  it("builds list query strings and encodes ids", async () => {
    const { fetch, calls } = fake(200, { items: [], next_cursor: null });
    await client(fetch).listDatasources({ limit: 10, cursor: DS });
    assert.equal(calls[0]?.url, `http://gw.test/v1/datasources?limit=10&cursor=${DS}`);
    await client(fetch).listDatasources();
    assert.equal(calls[1]?.url, "http://gw.test/v1/datasources");

    const one = fake(404, envelope("not_found"));
    await assert.rejects(client(one.fetch).getDatasource("../../admin"), ApiError);
    assert.equal(one.calls[0]?.url, "http://gw.test/v1/datasources/..%2F..%2Fadmin");
  });

  it("returns generate and validate results", async () => {
    const ir: IR = {
      version: IR_VERSION,
      resource: "shop.orders",
      select: [{ field: { column: "id" } }],
      where: {
        op: "gte",
        field: { column: "placed_at" },
        value: { relative: { unit: "day", amount: -7 } },
      },
      limit: 5,
    };
    const schema = {
      snapshot_version: 1,
      snapshot_sha256: "a".repeat(64),
      overrides_revision: 0,
      effective_sha256: "b".repeat(64),
    };
    const query = {
      dialect: "postgresql",
      text: 'SELECT t0."id" AS "id" FROM "shop"."orders" AS t0 WHERE t0."tenant_id" = $1::text LIMIT $2::bigint',
      parameters: [
        { position: 1, type: "text", value: "alpha_outfitters" },
        { position: 2, type: "bigint", value: 5 },
      ],
      columns: [{ name: "id", category: "integer", array: false, nullable: false }],
    };
    const gen = {
      status: "ok",
      mode: "generation_only",
      datasource_id: DS,
      engine: "fake",
      simulated: true,
      ir,
      query,
      warnings: [],
      schema,
    };
    const g = fake(200, gen);
    const res = await client(g.fetch).generate({ datasource_id: DS, question: "orders" });
    assert.equal(res.simulated, true);
    assert.equal(res.query?.columns[0]?.category, "integer");
    assert.equal(res.schema?.snapshot_version, 1);
    assert.deepEqual(g.calls[0]?.body, { datasource_id: DS, question: "orders" });

    const ok = fake(200, {
      valid: true,
      datasource_id: DS,
      issues: [],
      warnings: [],
      ir,
      query,
      schema,
    });
    const vr = await client(ok.fetch).validate({ datasource_id: DS, ir });
    assert.equal(vr.valid, true);
    assert.deepEqual(ok.calls[0]?.body, { datasource_id: DS, ir });

    const bad = fake(200, {
      valid: false,
      datasource_id: DS,
      issues: [{ path: "/tenant_id", code: "forbidden_field", message: "m" }],
      warnings: [],
      schema,
    });
    const br = await client(bad.fetch).validate({
      datasource_id: DS,
      ir: { ...ir, tenant_id: "beta_books" },
    });
    assert.equal(br.valid, false);
    assert.equal(br.issues[0]?.code, "forbidden_field");
    assert.equal(br.query, undefined);
  });

  it("maps schema_not_registered and the generation failures", async () => {
    for (const [status, code] of [
      [409, "schema_not_registered"],
      [502, "generation_failed"],
      [504, "generation_timeout"],
      [422, "question_unsupported"],
      [422, "prompt_budget_exceeded"],
    ] as const) {
      const { fetch } = fake(status, envelope(code));
      const err = await client(fetch)
        .generate({ datasource_id: DS, question: "orders" })
        .catch((e: unknown) => e);
      assert.ok(isApiError(err, code), `${code}: ${String(err)}`);
    }
  });
});

describe("model engine", () => {
  it("returns generation provenance", async () => {
    const { fetch } = fake(200, {
      status: "ok",
      mode: "generation_only",
      datasource_id: DS,
      engine: "model",
      simulated: false,
      warnings: [],
      generation: {
        provider: "anthropic",
        model: "claude-opus-5-5",
        prompt_version: "intent/v4",
        calls: 2,
        repairs: 1,
        retrieval: {
          schema_scope: "selected",
          method: "hybrid",
          resources: ["shop.orders", "shop.customers"],
          joined: ["shop.customers"],
          vocabulary: [
            {
              id: `voc_${"0".repeat(24)}`,
              resource: "shop.orders",
              column: "status",
              value: "cancelled",
              match: "alias",
            },
          ],
        },
      },
    });
    const r = await client(fetch).generate({ datasource_id: DS, question: "orders" });
    assert.equal(r.engine, "model");
    assert.equal(r.generation?.prompt_version, "intent/v4");
    assert.equal(r.generation?.repairs, 1);
    assert.equal(r.generation?.retrieval?.vocabulary[0]?.value, "cancelled");
  });

  const hanging: FetchLike = (_url, init) =>
    new Promise((_resolve, reject) => {
      init.signal?.addEventListener("abort", () => reject(init.signal?.reason));
    });

  it("gives generate its own, longer deadline", async () => {
    const c = new QueryBridgeClient({
      baseUrl: "http://gw.test",
      apiKey: KEY,
      principal: alice,
      fetch: hanging,
      timeoutMs: 10_000,
      generateTimeoutMs: 30,
    });
    assert.equal(new QueryBridgeClient({ baseUrl: "http://gw.test" }).generateTimeoutMs, 75_000);
    await assert.rejects(c.generate({ datasource_id: DS, question: "orders" }), (err: unknown) => {
      assert.ok(err instanceof TimeoutError);
      assert.equal(err.timeoutMs, 30);
      return true;
    });
    // A per-request deadline wins, for generate and other calls; forPrincipal keeps the setting.
    await assert.rejects(
      c.forPrincipal(alice).generate({ datasource_id: DS, question: "orders" }, { timeoutMs: 20 }),
      (err: unknown) => err instanceof TimeoutError && err.timeoutMs === 20,
    );
    await assert.rejects(
      c.listDatasources({}, { timeoutMs: 25 }),
      (err: unknown) => err instanceof TimeoutError && err.timeoutMs === 25,
    );
  });

  it("rejects invalid deadlines", async () => {
    assert.throws(
      () => new QueryBridgeClient({ baseUrl: "http://gw.test", generateTimeoutMs: 0 }),
      ConfigError,
    );
    const { fetch } = fake(200, {});
    await assert.rejects(
      client(fetch).generate({ datasource_id: DS, question: "q" }, { timeoutMs: 1.5 }),
      ConfigError,
    );
  });
});

describe("error mapping", () => {
  it("maps error envelopes to ApiError", async () => {
    const { fetch } = fake(403, envelope("tenant_not_allowed"));
    await assert.rejects(client(fetch).whoami(), (err: unknown) => {
      assert.ok(err instanceof ApiError);
      assert.equal(err.status, 403);
      assert.equal(err.apiCode, "tenant_not_allowed");
      assert.equal(err.requestId, "req-err");
      assert.equal(err.code, "api_error");
      assert.ok(isApiError(err, "tenant_not_allowed"));
      assert.ok(!isApiError(err, "unauthenticated"));
      return true;
    });
  });

  it("keeps field details and drops malformed ones", async () => {
    const { fetch } = fake(
      400,
      envelope("forbidden_field", [{ field: "tenant_id", reason: "forbidden" }, { bogus: 1 }]),
    );
    await assert.rejects(
      client(fetch).createDatasource({ name: "x", kind: "postgresql" }),
      (err: unknown) => {
        assert.ok(isApiError(err, "forbidden_field"));
        assert.deepEqual(err.details, [{ field: "tenant_id", reason: "forbidden" }]);
        return true;
      },
    );
  });

  it("maps execute to execution_disabled", async () => {
    const { fetch } = fake(403, envelope("execution_disabled"));
    await assert.rejects(
      client(fetch).execute({
        datasource_id: DS,
        ir: { version: IR_VERSION, resource: "shop.orders", limit: 1 },
      }),
      (err: unknown) => isApiError(err, "execution_disabled"),
    );
  });

  it("uses HttpError when there is no envelope", async () => {
    const { fetch } = fake(502, "<html>bad gateway</html>", { "content-type": "text/html" });
    await assert.rejects(client(fetch).whoami(), HttpError);
    const j = fake(500, "{oops", JSON_CT);
    await assert.rejects(client(j.fetch).whoami(), HttpError);
  });

  it("rejects malformed success bodies", async () => {
    for (const [status, body, headers] of [
      [200, { unexpected: true }, JSON_CT],
      [200, "not json", JSON_CT],
      [200, "ok", { "content-type": "text/plain" }],
      [201, [], JSON_CT],
    ] as const) {
      const { fetch } = fake(status, body, headers);
      const c = client(fetch);
      const p = status === 201 ? c.createDatasource({ name: "x", kind: "postgresql" }) : c.whoami();
      await assert.rejects(p, InvalidResponseError);
    }
  });
});
