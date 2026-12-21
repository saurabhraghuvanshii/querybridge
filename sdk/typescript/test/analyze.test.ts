import assert from "node:assert/strict";
import { describe, it } from "node:test";

import {
  InvalidResponseError,
  isApiError,
  QueryBridgeClient,
  type QueryBridgeClientOptions,
  TimeoutError,
} from "../src/index.js";

const DS = "ds_0123456789abcdef0123456789abcdef";
const ask = { datasource_id: DS, question: "How did revenue change?", limits: { queries: 2 } };

const base = {
  datasource_id: DS,
  simulated: false,
  queries: [],
  steps: [{ step: 1, outcome: "answer", tool_calls: [], tokens: 900, duration_ms: 700.5 }],
};
const answer = {
  facts: [
    {
      id: "f1",
      label: "Revenue in January 2026",
      value: "1644.58",
      category: "decimal",
      query: "q1",
      step: 1,
      plan_id: `plan_${"0".repeat(64)}`,
      row: 0,
      column: "revenue",
    },
  ],
  computed: [],
  inferences: [
    {
      text: "Revenue was 9999.",
      basis: ["f1"],
      check: "unsupported",
      numbers: [{ text: "9999", status: "unsupported" }],
    },
  ],
};

function client(
  fetch: (url: string, init: RequestInit) => Promise<Response>,
  more: Partial<QueryBridgeClientOptions> = {},
) {
  return new QueryBridgeClient({
    baseUrl: "http://gw.test",
    apiKey: `qbk_0123456789abcdef.${"A".repeat(43)}`,
    principal: { tenant: "alpha_outfitters", subject: "dev-1" },
    fetch,
    ...more,
  });
}

const json = (status: number, body: unknown) =>
  new Response(JSON.stringify(body), {
    status,
    headers: { "content-type": "application/json" },
  });

describe("analyze", () => {
  it("returns the answer, or why there is none", async () => {
    let sent: { url: string; body: unknown } | undefined;
    const ok = await client(async (url, init) => {
      sent = { url, body: JSON.parse(String(init.body)) };
      return json(200, { ...base, status: "completed", answer });
    }).analyze(ask);
    assert.deepEqual(sent, { url: "http://gw.test/v1/analyses", body: ask });
    assert.ok(ok.status === "completed");
    assert.equal(ok.answer.facts[0]?.value, "1644.58");
    assert.equal(ok.answer.inferences[0]?.check, "unsupported");

    const incomplete = { reason: "query_limit", message: "m" };
    const cut = await client(async () =>
      json(200, { ...base, status: "incomplete", incomplete }),
    ).analyze(ask);
    assert.ok(cut.status === "incomplete");
    assert.equal(cut.incomplete.reason, "query_limit");
    assert.equal(cut.steps.length, 1);
  });

  it("rejects a response without the announced outcome", async () => {
    for (const body of [
      { ...base, status: "completed" },
      { ...base, status: "completed", answer: { ...answer, inferences: undefined } },
      { ...base, status: "clarification_needed" },
      { ...base, status: "incomplete" },
      { ...base, status: "ok", answer },
      { status: "completed", answer },
    ]) {
      await assert.rejects(client(async () => json(200, body)).analyze(ask), InvalidResponseError);
    }
  });

  it("maps errors and has its own deadline", async () => {
    const error = { code: "analysis_disabled", message: "m", request_id: "r" };
    await assert.rejects(client(async () => json(403, { error })).analyze(ask), (e: unknown) =>
      isApiError(e, "analysis_disabled"),
    );
    const hang = (_url: string, init: RequestInit) =>
      new Promise<Response>((_resolve, reject) => {
        // Keeps the process alive: AbortSignal.timeout does not.
        const t = setTimeout(() => reject(new Error("not aborted")), 5_000);
        init.signal?.addEventListener("abort", () => {
          clearTimeout(t);
          reject(init.signal?.reason);
        });
      });
    assert.equal(client(hang).analyzeTimeoutMs, 135_000);
    await assert.rejects(
      client(hang, { analyzeTimeoutMs: 20 }).analyze(ask),
      (e: unknown) => e instanceof TimeoutError && e.timeoutMs === 20,
    );
  });
});
