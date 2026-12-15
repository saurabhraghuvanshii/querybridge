import assert from "node:assert/strict";
import { describe, it } from "node:test";

import {
  ApiError,
  ConfigError,
  type FetchLike,
  InvalidResponseError,
  isApiError,
  QueryBridgeClient,
  type SchemaSnapshot,
} from "../src/index.js";

const KEY = `qbk_0123456789abcdef.${"A".repeat(43)}`;
const DS = "ds_0123456789abcdef0123456789abcdef";
const JSON_CT = { "content-type": "application/json; charset=utf-8" };

interface Captured {
  url: string;
  method: string;
  headers: Record<string, string>;
  body: unknown;
}

function fake(status: number, body: unknown) {
  const calls: Captured[] = [];
  const fetch: FetchLike = async (url, init) => {
    calls.push({
      url,
      method: String(init.method),
      headers: { ...(init.headers as Record<string, string>) },
      body: init.body === undefined ? undefined : JSON.parse(String(init.body)),
    });
    return new Response(JSON.stringify(body), { status, headers: JSON_CT });
  };
  return { fetch, calls };
}

const client = (fetch: FetchLike) =>
  new QueryBridgeClient({
    baseUrl: "http://gw.test",
    apiKey: KEY,
    principal: { tenant: "alpha_outfitters", subject: "dev-1" },
    fetch,
  });

const meta = {
  datasource_id: DS,
  version: 2,
  content_sha256: "a".repeat(64),
  format: "qb.schema/v1",
  method: "upload",
  resource_count: 1,
  relationship_count: 0,
  warning_count: 0,
  created_by_application: "app",
  created_by_subject: "dev-1",
  created_at: "2026-12-16T00:00:00Z",
};

const snapshot: SchemaSnapshot = {
  format: "qb.schema/v1",
  enums: [],
  resources: [
    {
      schema: "shop",
      name: "orders",
      kind: "table",
      description: "",
      columns: [
        {
          name: "id",
          position: 1,
          type: "bigint",
          category: "integer",
          array: false,
          nullable: false,
          has_default: false,
          generated: false,
          description: "",
        },
      ],
      primary_key: { name: "orders_pkey", columns: ["id"] },
      unique_keys: [],
      checks: [],
      indexes: [],
    },
  ],
  relationships: [],
  warnings: [],
};

describe("schema registry methods", () => {
  it("uploads snapshots and accepts both 201 (new) and 200 (unchanged)", async () => {
    for (const [status, created] of [
      [201, true],
      [200, false],
    ] as const) {
      const { fetch, calls } = fake(status, { created, snapshot: meta, warnings: [] });
      const res = await client(fetch).uploadSchemaSnapshot(DS, snapshot);
      assert.equal(res.created, created);
      assert.equal(calls[0]?.method, "POST");
      assert.equal(calls[0]?.url, `http://gw.test/v1/datasources/${DS}/schema/snapshots`);
      assert.deepEqual(calls[0]?.body, snapshot);
      assert.equal(calls[0]?.headers["QB-Tenant"], "alpha_outfitters");
    }
  });

  it("discovers via the gateway and maps introspection errors", async () => {
    const ok = fake(201, { created: true, snapshot: meta, warnings: ["w"] });
    const res = await client(ok.fetch).discoverSchema(DS, { schemas: ["shop"] });
    assert.deepEqual(res.warnings, ["w"]);
    assert.deepEqual(ok.calls[0]?.body, { schemas: ["shop"] });
    assert.ok(ok.calls[0]?.url.endsWith("/schema/discover"));

    for (const [status, code] of [
      [409, "introspection_not_configured"],
      [502, "introspection_failed"],
    ] as const) {
      const bad = fake(status, { error: { code, message: "m", request_id: "r" } });
      const err = await client(bad.fetch)
        .discoverSchema(DS, { schemas: ["shop"] })
        .catch((e: unknown) => e);
      assert.ok(err instanceof ApiError && isApiError(err, code), `${code}: ${String(err)}`);
    }
  });

  it("builds list, get, diff, effective and overrides requests", async () => {
    const list = fake(200, { items: [meta], next_cursor: "2" });
    await client(list.fetch).listSchemaSnapshots(DS, { limit: 1, cursor: "3" });
    assert.equal(
      list.calls[0]?.url,
      `http://gw.test/v1/datasources/${DS}/schema/snapshots?limit=1&cursor=3`,
    );

    const get = fake(200, { ...meta, document: snapshot });
    assert.equal((await client(get.fetch).getSchemaSnapshot(DS, 2)).version, 2);
    assert.ok(get.calls[0]?.url.endsWith("/schema/snapshots/2"));
    await assert.rejects(client(get.fetch).getSchemaSnapshot(DS, 0), ConfigError);
    await assert.rejects(client(get.fetch).getSchemaSnapshot(DS, 1.5), ConfigError);

    const diff = fake(200, { from: 1, to: 2, changed_resources: [] });
    await client(diff.fetch).diffSchema(DS, { from: 1 });
    assert.ok(diff.calls[0]?.url.endsWith("/schema/diff?from=1"));

    const eff = fake(200, { snapshot_version: 2, resources: [], issues: [] });
    await client(eff.fetch).getSchema(DS);
    assert.ok(eff.calls[0]?.url.endsWith(`/v1/datasources/${DS}/schema`));

    const put = fake(200, { revision: 1, overrides: {}, issues: [] });
    await client(put.fetch).putSchemaOverrides(DS, {
      revision: 0,
      overrides: { resources: { "shop.orders": { synonyms: ["purchases"] } } },
    });
    assert.equal(put.calls[0]?.method, "PUT");
    assert.deepEqual(put.calls[0]?.body, {
      revision: 0,
      overrides: { resources: { "shop.orders": { synonyms: ["purchases"] } } },
    });

    const conflict = fake(409, { error: { code: "conflict", message: "m", request_id: "r" } });
    await assert.rejects(
      client(conflict.fetch).putSchemaOverrides(DS, { revision: 0, overrides: {} }),
      (e: unknown) => isApiError(e, "conflict"),
    );
  });

  it("patches datasources, including clearing the introspection reference", async () => {
    const ds = { id: DS, tenant_id: "alpha_outfitters", name: "shop", mode: "generation_only" };
    const { fetch, calls } = fake(200, ds);
    await client(fetch).updateDatasource(DS, { introspection_credential_ref: null });
    assert.equal(calls[0]?.method, "PATCH");
    assert.deepEqual(calls[0]?.body, { introspection_credential_ref: null });
  });

  it("encodes datasource ids and rejects malformed responses", async () => {
    const { fetch, calls } = fake(200, { items: "nope" });
    await assert.rejects(client(fetch).listSchemaSnapshots("../x"), InvalidResponseError);
    assert.ok(calls[0]?.url.includes("/v1/datasources/..%2Fx/schema/snapshots"));
    const bad = fake(200, { created: true });
    await assert.rejects(
      client(bad.fetch).uploadSchemaSnapshot(DS, snapshot),
      InvalidResponseError,
    );
  });
});
