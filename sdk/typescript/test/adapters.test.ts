import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { describe, it } from "node:test";

import {
  type CompiledQuery,
  InvalidResponseError,
  mongoCommand,
  QueryBridgeClient,
} from "../src/index.js";

const client = (body: unknown, urls: string[] = []) =>
  new QueryBridgeClient({
    baseUrl: "http://gw.test",
    apiKey: `qbk_0123456789abcdef.${"A".repeat(43)}`,
    principal: { tenant: "alpha_outfitters", subject: "dev-1" },
    fetch: async (url) => {
      urls.push(String(url));
      return new Response(JSON.stringify(body), {
        status: 200,
        headers: { "content-type": "application/json" },
      });
    },
  });

describe("listAdapters", () => {
  it("returns the adapters", async () => {
    const urls: string[] = [];
    const items = await client({ items: [{ kind: "mongodb" }] }, urls).listAdapters();
    assert.equal(items[0]?.kind, "mongodb");
    assert.deepEqual(urls, ["http://gw.test/v1/adapters"]);
  });

  it("rejects malformed responses", async () => {
    await assert.rejects(client({ adapters: [] }).listAdapters(), InvalidResponseError);
  });
});

describe("mongoCommand", () => {
  // The same vector as internal/mongodb TestBindVector. Tests run from dist/test.
  const vector = JSON.parse(
    readFileSync(
      new URL("../../../../internal/mongodb/testdata/bind.json", import.meta.url),
      "utf8",
    ),
  ) as { query: CompiledQuery; database: string; command: unknown };
  const query = (type: string, value: unknown): CompiledQuery => ({
    ...vector.query,
    parameters: [{ position: 1, type, value }],
  });

  it("binds every parameter as a literal", () => {
    assert.deepEqual(mongoCommand(vector.query), {
      database: vector.database,
      command: vector.command,
    });
  });

  it("refuses integers JavaScript has already rounded", () => {
    assert.throws(() => mongoCommand(query("long", 2 ** 53)), RangeError);
  });

  it("refuses values that do not match their type", () => {
    for (const [type, value] of [
      ["string", { $ne: null }],
      ["long", "1"],
      ["bool", 1],
      ["javascript", "x"],
    ] as const) {
      assert.throws(() => mongoCommand(query(type, value)), TypeError);
    }
  });

  it("refuses queries of other dialects", () => {
    assert.throws(() => mongoCommand({ ...vector.query, dialect: "postgresql" }), TypeError);
    assert.throws(() => mongoCommand({ ...vector.query, text: "{}" }), TypeError);
  });
});
