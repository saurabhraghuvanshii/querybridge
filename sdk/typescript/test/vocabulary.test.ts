import assert from "node:assert/strict";
import { describe, it } from "node:test";

import {
  type FetchLike,
  InvalidResponseError,
  isApiError,
  QueryBridgeClient,
  TimeoutError,
} from "../src/index.js";

const DS = "ds_0123456789abcdef0123456789abcdef";

function fake(status: number, body: unknown) {
  const calls: { url: string; init: RequestInit }[] = [];
  const fetch: FetchLike = async (url, init) => {
    calls.push({ url, init });
    return new Response(JSON.stringify(body), {
      status,
      headers: { "content-type": "application/json" },
    });
  };
  return { fetch, calls };
}

const client = (fetch: FetchLike, timeoutMs?: number) =>
  new QueryBridgeClient({
    baseUrl: "http://gw.test",
    apiKey: `qbk_0123456789abcdef.${"A".repeat(43)}`,
    principal: { tenant: "alpha_outfitters", subject: "dev-1" },
    fetch,
    ...(timeoutMs === undefined ? {} : { timeoutMs }),
  });

const vocabulary = { datasource_id: DS, revision: 1, terms: [], issues: [] };
const status = { datasource_id: DS, status: "ready", chunks: 3, embedded: 3 };

describe("vocabulary", () => {
  it("gets and replaces terms", async () => {
    const { fetch, calls } = fake(200, vocabulary);
    const c = client(fetch);
    assert.equal((await c.getVocabulary(DS)).revision, 1);
    const terms = [
      { resource: "shop.orders", column: "status", value: "cancelled", aliases: ["called off"] },
    ];
    await c.putVocabulary(DS, { revision: 1, terms });
    assert.deepEqual(
      calls.map((x) => [x.init.method, x.url]),
      [
        ["GET", `http://gw.test/v1/datasources/${DS}/vocabulary`],
        ["PUT", `http://gw.test/v1/datasources/${DS}/vocabulary`],
      ],
    );
    assert.deepEqual(JSON.parse(String(calls[1]?.init.body)), { revision: 1, terms });
  });

  it("rejects malformed responses", async () => {
    await assert.rejects(
      client(fake(200, { revision: 1 }).fetch).getVocabulary(DS),
      InvalidResponseError,
    );
  });
});

describe("search index", () => {
  it("gets status and refreshes without a body", async () => {
    const { fetch, calls } = fake(200, { ...status, computed: 2 });
    const c = client(fetch);
    assert.equal((await c.getSearchIndex(DS)).status, "ready");
    assert.equal((await c.refreshSearchIndex(DS)).computed, 2);
    assert.equal(calls[1]?.url, `http://gw.test/v1/datasources/${DS}/search-index/refresh`);
    assert.equal(calls[1]?.init.method, "POST");
    assert.equal(calls[1]?.init.body, undefined);
  });

  it("maps embedding_failed", async () => {
    const body = { error: { code: "embedding_failed", message: "m", request_id: "r" } };
    await assert.rejects(client(fake(502, body).fetch).refreshSearchIndex(DS), (e: unknown) =>
      isApiError(e, "embedding_failed"),
    );
  });

  it("gives a refresh its own deadline", async () => {
    const slow: FetchLike = (_url, init) =>
      new Promise((resolve, reject) => {
        const t = setTimeout(
          () =>
            resolve(
              new Response(JSON.stringify({ ...status, computed: 0 }), {
                headers: { "content-type": "application/json" },
              }),
            ),
          60,
        );
        init.signal?.addEventListener("abort", () => {
          clearTimeout(t);
          reject(init.signal?.reason);
        });
      });
    const c = client(slow, 20);
    await assert.rejects(c.getSearchIndex(DS), TimeoutError);
    assert.equal((await c.refreshSearchIndex(DS)).computed, 0);
    await assert.rejects(c.refreshSearchIndex(DS, { timeoutMs: 10 }), TimeoutError);
  });
});
