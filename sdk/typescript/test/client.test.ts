import assert from "node:assert/strict";
import { createServer, type Server } from "node:http";
import type { AddressInfo } from "node:net";
import { after, before, describe, it } from "node:test";

import {
  AbortedError,
  ConfigError,
  type FetchLike,
  HttpError,
  InvalidResponseError,
  NetworkError,
  QueryBridgeClient,
  QueryBridgeError,
  TimeoutError,
} from "../src/index.js";

const JSON_CT = { "content-type": "application/json; charset=utf-8", "x-request-id": "req-1" };

function fakeFetch(status: number, body: unknown, headers: Record<string, string> = JSON_CT) {
  const calls: { url: string; init: RequestInit }[] = [];
  const fetch: FetchLike = async (url, init) => {
    calls.push({ url, init });
    const text = typeof body === "string" ? body : JSON.stringify(body);
    return new Response(text, { status, headers });
  };
  return { fetch, calls };
}

function client(fetch: FetchLike, timeoutMs = 1000) {
  return new QueryBridgeClient({ baseUrl: "http://gateway.test/", fetch, timeoutMs });
}

describe("constructor validation", () => {
  const cases: [string, Record<string, unknown>][] = [
    ["empty baseUrl", { baseUrl: "" }],
    ["relative baseUrl", { baseUrl: "/api" }],
    ["non-http scheme", { baseUrl: "file:///etc/passwd" }],
    ["credentials in URL", { baseUrl: "http://user:pass@gateway.test" }],
    ["query string", { baseUrl: "http://gateway.test?token=x" }],
    ["fragment", { baseUrl: "http://gateway.test#x" }],
    ["zero timeout", { baseUrl: "http://gateway.test", timeoutMs: 0 }],
    ["fractional timeout", { baseUrl: "http://gateway.test", timeoutMs: 1.5 }],
    ["huge timeout", { baseUrl: "http://gateway.test", timeoutMs: 10_000_000 }],
  ];
  for (const [name, opts] of cases) {
    it(`rejects ${name}`, () => {
      assert.throws(
        () => new QueryBridgeClient(opts as never),
        (err: unknown) => err instanceof ConfigError && err.code === "invalid_config",
      );
    });
  }

  it("normalises trailing slashes and keeps path prefixes", () => {
    const { fetch } = fakeFetch(200, {});
    assert.equal(
      new QueryBridgeClient({ baseUrl: "https://h.test/qb//", fetch }).baseUrl,
      "https://h.test/qb",
    );
    assert.equal(
      new QueryBridgeClient({ baseUrl: " http://h.test ", fetch }).baseUrl,
      "http://h.test",
    );
  });
});

describe("health()", () => {
  it("returns the liveness body and sends a safe request", async () => {
    const { fetch, calls } = fakeFetch(200, {
      status: "ok",
      service: "querybridge-gateway",
      version: "dev",
    });
    const res = await client(fetch).health();
    assert.deepEqual(res, { status: "ok", service: "querybridge-gateway", version: "dev" });
    assert.equal(calls.length, 1);
    assert.equal(calls[0]?.url, "http://gateway.test/healthz");
    assert.equal(calls[0]?.init.method, "GET");
    assert.equal(calls[0]?.init.redirect, "error");
  });

  it("maps unexpected status to HttpError with request id", async () => {
    const { fetch } = fakeFetch(500, "boom", {
      "content-type": "text/plain",
      "x-request-id": "abc",
    });
    await assert.rejects(client(fetch).health(), (err: unknown) => {
      assert.ok(err instanceof HttpError);
      assert.equal(err.status, 500);
      assert.equal(err.requestId, "abc");
      assert.equal(err.code, "http_error");
      return true;
    });
  });

  const invalid: [string, number, unknown, Record<string, string>?][] = [
    ["wrong shape", 200, { status: "ok" }],
    ["wrong status value", 200, { status: "up", service: "s", version: "v" }],
    ["array body", 200, []],
    ["malformed JSON", 200, "{not json"],
    ["non-JSON content type", 200, "ok", { "content-type": "text/plain" }],
    [
      "oversized body",
      200,
      JSON.stringify({ status: "ok", service: "s", version: "v", pad: "x".repeat(1_100_000) }),
    ],
  ];
  for (const [name, status, body, headers] of invalid) {
    it(`rejects ${name} as InvalidResponseError`, async () => {
      const { fetch } = fakeFetch(status, body, headers);
      await assert.rejects(client(fetch).health(), InvalidResponseError);
    });
  }
});

describe("ready()", () => {
  it("reports ready on 200", async () => {
    const { fetch, calls } = fakeFetch(200, { status: "ready", checks: { metadata_store: "ok" } });
    const res = await client(fetch).ready();
    assert.deepEqual(res, { ready: true, status: "ready", checks: { metadata_store: "ok" } });
    assert.equal(calls[0]?.url, "http://gateway.test/readyz");
  });

  it("reports not ready on 503 without throwing", async () => {
    const { fetch } = fakeFetch(503, {
      status: "not_ready",
      checks: { metadata_store: "unavailable" },
    });
    const res = await client(fetch).ready();
    assert.equal(res.ready, false);
    assert.equal(res.checks.metadata_store, "unavailable");
  });

  it("rejects status/body disagreement", async () => {
    const { fetch } = fakeFetch(200, { status: "not_ready", checks: {} });
    await assert.rejects(client(fetch).ready(), InvalidResponseError);
    const { fetch: f2 } = fakeFetch(503, { status: "ready", checks: {} });
    await assert.rejects(client(f2).ready(), InvalidResponseError);
  });

  it("rejects non-string check values", async () => {
    const { fetch } = fakeFetch(200, { status: "ready", checks: { db: 1 } });
    await assert.rejects(client(fetch).ready(), InvalidResponseError);
  });

  it("maps 404 to HttpError", async () => {
    const { fetch } = fakeFetch(404, "not found", { "content-type": "text/plain" });
    await assert.rejects(client(fetch).ready(), HttpError);
  });
});

describe("transport failures", () => {
  const hanging: FetchLike = (_url, init) =>
    new Promise((_resolve, reject) => {
      init.signal?.addEventListener("abort", () => reject(init.signal?.reason));
    });

  it("times out with TimeoutError", async () => {
    await assert.rejects(client(hanging, 20).health(), (err: unknown) => {
      assert.ok(err instanceof TimeoutError);
      assert.equal(err.timeoutMs, 20);
      return true;
    });
  });

  it("honours caller cancellation with AbortedError", async () => {
    const ac = new AbortController();
    const p = client(hanging, 5000).health({ signal: ac.signal });
    ac.abort(new Error("user cancelled"));
    await assert.rejects(p, AbortedError);
  });

  it("wraps network failures in NetworkError", async () => {
    const failing: FetchLike = async () => {
      throw new TypeError("fetch failed");
    };
    await assert.rejects(client(failing).health(), (err: unknown) => {
      assert.ok(err instanceof NetworkError);
      assert.ok(err instanceof QueryBridgeError);
      assert.ok(err.cause instanceof TypeError);
      return true;
    });
  });
});

describe("against a real HTTP server", () => {
  let server: Server;
  let baseUrl: string;

  before(async () => {
    server = createServer((req, res) => {
      if (req.url === "/healthz") {
        res
          .writeHead(200, JSON_CT)
          .end(JSON.stringify({ status: "ok", service: "s", version: "v" }));
      } else if (req.url === "/readyz") {
        res
          .writeHead(503, JSON_CT)
          .end(JSON.stringify({ status: "not_ready", checks: { metadata_store: "timeout" } }));
      } else {
        res.writeHead(404).end();
      }
    });
    await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", resolve));
    baseUrl = `http://127.0.0.1:${(server.address() as AddressInfo).port}`;
  });

  after(() => new Promise<void>((resolve) => server.close(() => resolve())));

  it("uses global fetch end-to-end", async () => {
    const c = new QueryBridgeClient({ baseUrl });
    assert.equal((await c.health()).status, "ok");
    assert.deepEqual(await c.ready(), {
      ready: false,
      status: "not_ready",
      checks: { metadata_store: "timeout" },
    });
  });

  it("reports NetworkError when nothing listens", async () => {
    const c = new QueryBridgeClient({ baseUrl: "http://127.0.0.1:1" });
    await assert.rejects(c.health(), NetworkError);
  });
});
