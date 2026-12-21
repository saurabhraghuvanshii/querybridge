import assert from "node:assert/strict";
import { describe, it } from "node:test";

import {
  AbortedError,
  type ExecuteResponse,
  InvalidResponseError,
  isApiError,
  QueryBridgeClient,
  TimeoutError,
} from "../src/index.js";

const DS = "ds_0123456789abcdef0123456789abcdef";
const PLAN = `plan_${"0".repeat(64)}`;

const response: ExecuteResponse = {
  status: "ok",
  datasource_id: DS,
  plan_id: PLAN,
  ir: { version: "qb.ir/v1", resource: "shop.orders", limit: 2 },
  query: { dialect: "postgresql", text: "SELECT 1", parameters: [], columns: [] },
  columns: [
    { name: "id", category: "integer", array: false, nullable: false },
    { name: "total", category: "decimal", array: false, nullable: true },
    { name: "tags", category: "text", array: true, nullable: false },
  ],
  rows: [
    [7, "10.50", ["a", null]],
    ["9007199254740993", null, []],
  ],
  row_count: 2,
  truncated: true,
  duration_ms: 3,
  warnings: [],
  schema: {
    snapshot_version: 1,
    snapshot_sha256: "0".repeat(64),
    overrides_revision: 0,
    effective_sha256: "0".repeat(64),
  },
  policy: { revision: 1, sha256: "0".repeat(64) },
};

function client(
  fetch: (url: string, init: RequestInit) => Promise<Response>,
  executeTimeoutMs?: number,
) {
  return new QueryBridgeClient({
    baseUrl: "http://gw.test",
    apiKey: `qbk_0123456789abcdef.${"A".repeat(43)}`,
    principal: { tenant: "alpha_outfitters", subject: "dev-1" },
    fetch,
    ...(executeTimeoutMs === undefined ? {} : { executeTimeoutMs }),
  });
}

const json = (status: number, body: unknown) =>
  new Response(JSON.stringify(body), {
    status,
    headers: { "content-type": "application/json" },
  });

/** Answers only by failing when the request is aborted. */
const hang = (_url: string, init: RequestInit) =>
  new Promise<Response>((_resolve, reject) => {
    // Keeps the process alive: AbortSignal.timeout does not.
    const t = setTimeout(() => reject(new Error("not aborted")), 5_000);
    init.signal?.addEventListener("abort", () => {
      clearTimeout(t);
      reject(init.signal?.reason);
    });
  });

describe("execute", () => {
  it("returns typed rows", async () => {
    let sent: { url: string; body: unknown } | undefined;
    const qb = client(async (url, init) => {
      sent = { url, body: JSON.parse(String(init.body)) };
      return json(200, response);
    });
    const req = { datasource_id: DS, ir: response.ir, plan_id: PLAN };
    const res = await qb.execute(req);
    assert.deepEqual(res, response);
    assert.equal(res.rows[1]?.[0], "9007199254740993");
    assert.deepEqual(sent, { url: "http://gw.test/v1/queries/execute", body: req });
  });

  it("rejects malformed responses", async () => {
    for (const body of [{}, { ...response, rows: {} }, { ...response, truncated: undefined }]) {
      const qb = client(async () => json(200, body));
      await assert.rejects(qb.execute({ datasource_id: DS, ir: {} }), InvalidResponseError);
    }
  });

  it("maps execution errors", async () => {
    for (const [status, code] of [
      [403, "execution_disabled"],
      [502, "execution_failed"],
      [503, "execution_busy"],
      [504, "execution_timeout"],
    ] as const) {
      const qb = client(async () =>
        json(status, { error: { code, message: "m", request_id: "r" } }),
      );
      await assert.rejects(qb.execute({ datasource_id: DS, ir: {} }), (e: unknown) =>
        isApiError(e, code),
      );
    }
  });

  it("has its own deadline and can be aborted", async () => {
    assert.equal(client(hang).executeTimeoutMs, 35_000);
    const qb = client(hang, 20);
    await assert.rejects(
      qb.execute({ datasource_id: DS, ir: {} }),
      (e: unknown) => e instanceof TimeoutError && e.timeoutMs === 20,
    );
    const abort = new AbortController();
    const pending = client(hang).execute({ datasource_id: DS, ir: {} }, { signal: abort.signal });
    abort.abort();
    await assert.rejects(pending, AbortedError);
  });
});
