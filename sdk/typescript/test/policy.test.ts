import assert from "node:assert/strict";
import { describe, it } from "node:test";

import {
  InvalidResponseError,
  isApiError,
  type PolicyDocument,
  QueryBridgeClient,
} from "../src/index.js";

const DS = "ds_0123456789abcdef0123456789abcdef";

const policy: PolicyDocument = {
  format: "qb.policy/v1",
  limits: { max_rows: 100, require_filter: { "shop.orders": ["created_at"] } },
  rules: [
    {
      id: "own",
      roles: ["*"],
      resources: {
        "shop.orders": {
          columns: ["*"],
          except: ["total_amount"],
          rows: { op: "eq", field: { column: "customer_ref" }, value: { principal: "subject" } },
        },
      },
    },
  ],
};

function client(status: number, body: unknown) {
  const calls: { url: string; init: RequestInit }[] = [];
  const qb = new QueryBridgeClient({
    baseUrl: "http://gw.test",
    apiKey: `qbk_0123456789abcdef.${"A".repeat(43)}`,
    principal: { tenant: "alpha_outfitters", subject: "dev-1" },
    fetch: async (url, init) => {
      calls.push({ url: String(url), init });
      return new Response(JSON.stringify(body), {
        status,
        headers: { "content-type": "application/json" },
      });
    },
  });
  return { qb, calls };
}

const envelope = (code: string) => ({ error: { code, message: "m", request_id: "r" } });

describe("policy", () => {
  it("gets and replaces the policy", async () => {
    const { qb, calls } = client(200, { datasource_id: DS, revision: 3, policy, issues: [] });
    assert.deepEqual((await qb.getPolicy(DS)).policy, policy);
    assert.equal((await qb.putPolicy(DS, { revision: 2, policy })).revision, 3);
    assert.deepEqual(
      calls.map((c) => [c.init.method, c.url]),
      [
        ["GET", `http://gw.test/v1/datasources/${DS}/policy`],
        ["PUT", `http://gw.test/v1/datasources/${DS}/policy`],
      ],
    );
    assert.deepEqual(JSON.parse(String(calls[1]?.init.body)), { revision: 2, policy });
  });

  it("accepts a datasource without a policy", async () => {
    const { qb } = client(200, { datasource_id: DS, revision: 0, policy: null, issues: [] });
    assert.equal((await qb.getPolicy(DS)).policy, null);
  });

  it("rejects malformed responses", async () => {
    const { qb } = client(200, { revision: 1, issues: [] });
    await assert.rejects(qb.getPolicy(DS), InvalidResponseError);
    await assert.rejects(qb.putPolicy(DS, { revision: 0, policy }), InvalidResponseError);
  });

  it("maps the policy errors", async () => {
    for (const [status, code] of [
      [403, "policy_required"],
      [409, "tenant_scope_required"],
      [409, "plan_changed"],
      [422, "invalid_query"],
    ] as const) {
      const { qb } = client(status, envelope(code));
      await assert.rejects(qb.execute({ datasource_id: DS, ir: {} }), (e: unknown) =>
        isApiError(e, code),
      );
    }
  });

  it("sends the plan_id with execute", async () => {
    const { qb, calls } = client(403, envelope("execution_disabled"));
    const plan_id = `plan_${"0".repeat(64)}`;
    await assert.rejects(qb.execute({ datasource_id: DS, ir: {}, plan_id }));
    assert.equal(JSON.parse(String(calls[0]?.init.body)).plan_id, plan_id);
  });
});
