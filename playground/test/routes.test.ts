import assert from "node:assert/strict";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import type { Server } from "node:http";
import type { AddressInfo } from "node:net";
import { tmpdir } from "node:os";
import path from "node:path";
import { after, before, beforeEach, describe, test } from "node:test";
import { startStub } from "../e2e/stub-gateway.mjs";
import * as api from "../src/server/api.ts";
import type { Env } from "../src/server/config.ts";
import { contentSecurityPolicy, isLocalHost } from "../src/server/guard.ts";
import { listUsers } from "../src/server/users.ts";

const SECRET = "S".repeat(43);
const KEY = `qbk_0123456789abcdef.${SECRET}`;
const HOST = "127.0.0.1:3000";
const IR = { version: "qb.ir/v1", resource: "shop.orders", limit: 5 };

let stub: Server;
let gateway: string;
let env: Env;

before(async () => {
  stub = (await startStub(0)) as Server;
  gateway = `http://127.0.0.1:${(stub.address() as AddressInfo).port}`;
  env = { QB_GATEWAY_URL: gateway, QB_API_KEY: KEY };
});
after(() => stub.close());
beforeEach(() => configure({}));

async function configure(settings: object) {
  await fetch(`${gateway}/stub`, { method: "PUT", body: JSON.stringify(settings) });
}
async function received(): Promise<Record<string, unknown>[]> {
  const res = await fetch(`${gateway}/stub`);
  return ((await res.json()) as { received: Record<string, unknown>[] }).received;
}

function get(route: string, headers: Record<string, string> = {}): Request {
  return new Request(`http://${HOST}/api/${route}`, { headers: { Host: HOST, ...headers } });
}
function post(route: string, body: unknown, headers: Record<string, string> = {}): Request {
  return new Request(`http://${HOST}/api/${route}`, {
    method: "POST",
    headers: {
      Host: HOST,
      Origin: `http://${HOST}`,
      "Sec-Fetch-Site": "same-origin",
      "Content-Type": "application/json",
      ...headers,
    },
    body: typeof body === "string" ? body : JSON.stringify(body),
  });
}

const args = { user: "alice", datasource_id: "ds_stub" };
const calls: [name: string, call: (env: Env) => Promise<Response>][] = [
  ["session", (e) => api.session(get("session?user=alice"), e)],
  ["schema", (e) => api.schema(get("schema?user=alice&datasource_id=ds_stub"), e)],
  ["generate", (e) => api.generate(post("generate", { ...args, question: "orders" }), e)],
  ["validate", (e) => api.validate(post("validate", { ...args, ir: IR }), e)],
  ["execute", (e) => api.execute(post("execute", { ...args, ir: IR, plan_id: "plan-1-5" }), e)],
];

describe("the API key", () => {
  for (const [name, call] of calls) {
    test(`${name}: reaches the gateway and never the browser`, async () => {
      const res = await call(env);
      const text = JSON.stringify([...res.headers]) + (await res.text());
      assert.equal(res.status, 200, text);
      assert.equal((await received())[0]?.authorization, `Bearer ${KEY}`);
      assert.ok(!text.includes(SECRET) && !text.includes("0123456789abcdef"), text);
      assert.equal(res.headers.get("cache-control"), "no-store");
    });

    test(`${name}: is not in errors either`, async () => {
      const dead = { ...env, QB_GATEWAY_URL: "http://127.0.0.1:1" };
      const broken = { ...env, QB_API_KEY: `${KEY}x` };
      const missing = { QB_GATEWAY_URL: gateway, QB_API_KEY_FILE: "/nonexistent/secret-path" };
      for (const [e, status, code] of [
        [dead, 502, "gateway_unreachable"],
        [broken, 500, "playground_setup"],
        [missing, 500, "playground_setup"],
      ] as const) {
        const res = await call(e);
        const text = await res.text();
        assert.equal(res.status, status, text);
        assert.equal(JSON.parse(text).code, code);
        assert.ok(!text.includes(SECRET) && !text.includes("secret-path"), text);
      }
    });
  }

  test("is read from a file for every request", async () => {
    const dir = mkdtempSync(path.join(tmpdir(), "qb-playground-"));
    try {
      const file = path.join(dir, "key");
      writeFileSync(file, `${KEY}\n`);
      const res = await api.session(get("session?user=alice"), {
        QB_GATEWAY_URL: gateway,
        QB_API_KEY_FILE: file,
      });
      assert.equal(res.status, 200);
    } finally {
      rmSync(dir, { recursive: true });
    }
  });
});

describe("the principal", () => {
  test("comes from the server's list", async () => {
    await api.session(get("session?user=bea"), env);
    const [me] = await received();
    assert.equal(me?.tenant, "beta_books");
    assert.equal(me?.subject, "bea@example.test");
    assert.equal(me?.roles, "analyst");
  });

  test("cannot be given by the browser", async () => {
    const forged: unknown[] = [
      { ...args, user: "mallory", question: "q" },
      { ...args, user: "constructor", question: "q" },
      { ...args, user: { tenant: "beta_books", subject: "x" }, question: "q" },
      { ...args, user: "", question: "q" },
      { ...args, tenant: "beta_books", question: "q" },
      { ...args, roles: ["admin"], question: "q" },
      { ...args, principal: { tenant: "beta_books" }, question: "q" },
      { datasource_id: "ds_stub", question: "q" },
    ];
    for (const body of forged) {
      const res = await api.generate(post("generate", body), env);
      assert.equal(res.status, 400, JSON.stringify(body));
    }
    for (const query of ["user=alice&tenant=beta_books", "user=nobody", ""]) {
      assert.equal((await api.session(get(`session?${query}`), env)).status, 400, query);
    }
    assert.deepEqual(await received(), []);
  });

  test("headers of the browser are not passed on", async () => {
    const headers = { "QB-Tenant": "beta_books", "QB-Roles": "admin", Authorization: "Bearer x" };
    await api.generate(post("generate", { ...args, question: "q" }, headers), env);
    const [call] = await received();
    assert.equal(call?.tenant, "alpha_outfitters");
    assert.equal(call?.roles, "analyst");
    assert.equal(call?.authorization, `Bearer ${KEY}`);
  });

  test("the browser learns names, not tenants and subjects", () => {
    for (const user of listUsers()) {
      assert.deepEqual(Object.keys(user), ["id", "name", "description"]);
    }
  });
});

describe("where a request comes from", () => {
  const body = { ...args, question: "q" };
  const refused: [why: string, request: () => Request][] = [
    ["another site", () => post("generate", body, { Origin: "http://evil.example" })],
    ["another local port", () => post("generate", body, { Origin: "http://127.0.0.1:9999" })],
    ["an opaque origin", () => post("generate", body, { Origin: "null" })],
    ["cross-site metadata", () => post("generate", body, { "Sec-Fetch-Site": "cross-site" })],
    ["same-site metadata", () => post("generate", body, { "Sec-Fetch-Site": "same-site" })],
    ["a form", () => post("generate", body, { "Content-Type": "text/plain" })],
    [
      "a rebound name",
      () =>
        post("generate", body, { Host: "evil.example:3000", Origin: "http://evil.example:3000" }),
    ],
    ["a cross-site read", () => get("session?user=alice", { "Sec-Fetch-Site": "cross-site" })],
    ["a read under a rebound name", () => get("session?user=alice", { Host: "evil.example" })],
  ];
  for (const [why, request] of refused) {
    test(`${why} is refused`, async () => {
      const req = request();
      const call = req.method === "GET" ? api.session : api.generate;
      assert.equal((await call(req, env)).status, 403);
      assert.deepEqual(await received(), []);
    });
  }

  test("a write without Origin is refused", async () => {
    const req = post("generate", body);
    req.headers.delete("origin");
    assert.equal((await api.generate(req, env)).status, 403);
  });

  test("only loopback names are local", () => {
    for (const host of ["127.0.0.1", "127.0.0.1:3000", "localhost:80", "LOCALHOST", "[::1]:3000"]) {
      assert.equal(isLocalHost(host), true, host);
    }
    for (const host of [
      null,
      "",
      "evil.example",
      "localhost.evil.example",
      "127.0.0.1.evil.example:3000",
      "127.0.0.1@evil.example",
      "localhost:3000:3000",
      "0.0.0.0:3000",
    ]) {
      assert.equal(isLocalHost(host), false, String(host));
    }
  });

  test("the policy for scripts allows no third party and nothing inline", () => {
    const csp = contentSecurityPolicy("abc", false);
    assert.ok(!csp.includes("unsafe") && !csp.includes("http"), csp);
    assert.match(csp, /default-src 'none'/);
    assert.match(csp, /frame-ancestors 'none'/);
  });
});

describe("arguments and answers", () => {
  test("malformed bodies are refused before the gateway is asked", async () => {
    for (const body of ["{", "[]", "null", '"x"', JSON.stringify({ ...args, question: 1 })]) {
      assert.equal((await api.generate(post("generate", body), env)).status, 400, body);
    }
    for (const ir of [undefined, null, [], "{}"]) {
      assert.equal((await api.validate(post("validate", { ...args, ir }), env)).status, 400);
    }
    const big = { ...args, question: "x".repeat(80_000) };
    assert.equal((await api.generate(post("generate", big), env)).status, 400);
    assert.deepEqual(await received(), []);
  });

  test("a query is never run without the plan that was shown", async () => {
    const res = await api.execute(post("execute", { ...args, ir: IR }), env);
    assert.equal(res.status, 400);
    assert.deepEqual(await received(), []);
  });

  test("gateway errors keep status, code and request ID", async () => {
    const res = await api.execute(post("execute", { ...args, ir: IR, plan_id: "old" }), env);
    assert.equal(res.status, 409);
    assert.deepEqual(await res.json(), {
      code: "plan_changed",
      message: "validate it again",
      details: [],
      request_id: "req-stub",
    });
  });

  test("results of another plan are not passed on", async () => {
    await configure({ execute: "other_plan" });
    const res = await api.execute(post("execute", { ...args, ir: IR, plan_id: "plan-1-5" }), env);
    assert.equal(res.status, 502);
    assert.equal((await res.json()).code, "invalid_response");
  });

  test("execution is offered only with the mode and the scope", async () => {
    const execution = async () =>
      (await (await api.session(get("session?user=alice"), env)).json()).execution;
    assert.deepEqual(await execution(), { enabled: true });
    await configure({ scopes: [] });
    assert.match((await execution()).reason, /query:execute/);
    await configure({ execution_enabled: false });
    assert.match((await execution()).reason, /only generates/);
  });
});
