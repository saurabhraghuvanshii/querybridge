import {
  ApiError,
  type QueryBridgeClient,
  QueryBridgeError,
  TimeoutError,
  type WhoAmI,
} from "@querybridge/sdk";
import { type ErrorBody, isExecuteResponse, type Session } from "../lib/contract.ts";
import { type Env, loadClient, SetupError } from "./config.ts";
import { refusal } from "./guard.ts";
import { principalOf } from "./users.ts";

/** The gateway accepts 64 KiB; a little more lets it answer with its own error. */
const MAX_BODY_BYTES = 72 * 1024;

type Args = Record<string, unknown>;
type Call = (qb: QueryBridgeClient, args: Args, signal: AbortSignal) => Promise<unknown>;

/** The request does not have the form that the playground's own page sends. */
class BadRequest extends Error {}

/**
 * Wraps `call` into a route: checks where the request comes from, accepts
 * exactly the arguments in `allowed`, and turns `user` into a principal from
 * the server's list.
 */
function route(allowed: readonly string[], call: Call) {
  return async (request: Request, env: Env = process.env): Promise<Response> => {
    const refused = refusal(request);
    if (refused !== undefined) return failure(403, "refused", refused);
    try {
      const args = await readArgs(request);
      const unknown = Object.keys(args).filter((k) => k !== "user" && !allowed.includes(k));
      if (unknown.length > 0) throw new BadRequest(`Unknown argument ${unknown[0]}.`);
      const principal = principalOf(text(args, "user"));
      if (principal === undefined) throw new BadRequest("Unknown demo user.");
      const qb = (await loadClient(env)).forPrincipal(principal);
      return json(200, await call(qb, args, request.signal));
    } catch (err) {
      return fromError(err);
    }
  };
}

export const session = route([], async (qb, _args, signal): Promise<Session> => {
  const me = await qb.whoami({ signal });
  const datasources: Session["datasources"] = [];
  let cursor: string | null = null;
  do {
    const page = await qb.listDatasources({ limit: 100, ...(cursor && { cursor }) }, { signal });
    for (const { id, name, kind, mode } of page.items) {
      // The page starts with the first one, so it should be one that can run.
      const first = me.execution_enabled && mode === "execution";
      datasources[first ? "unshift" : "push"]({ id, name, kind });
    }
    cursor = page.next_cursor;
  } while (cursor !== null && datasources.length < 500);
  return { engine: me.engine, execution: execution(me), datasources };
});

function execution(me: WhoAmI): Session["execution"] {
  if (!me.execution_enabled) {
    return { enabled: false, reason: "This gateway only generates queries. It does not run them." };
  }
  if (!me.scopes.includes("query:execute")) {
    return {
      enabled: false,
      reason: "The playground's API key may not run queries (scope query:execute).",
    };
  }
  return { enabled: true };
}

export const schema = route(["datasource_id"], (qb, args, signal) =>
  qb.getSchema(text(args, "datasource_id"), { signal }),
);

export const generate = route(["datasource_id", "question"], (qb, args, signal) =>
  qb.generate(
    { datasource_id: text(args, "datasource_id"), question: text(args, "question") },
    { signal },
  ),
);

export const validate = route(["datasource_id", "ir"], (qb, args, signal) =>
  qb.validate({ datasource_id: text(args, "datasource_id"), ir: record(args, "ir") }, { signal }),
);

export const execute = route(["datasource_id", "ir", "plan_id"], async (qb, args, signal) => {
  // Required here though optional in the API: the playground never runs
  // something that was not shown.
  const plan_id = text(args, "plan_id");
  const res = await qb.execute(
    { datasource_id: text(args, "datasource_id"), ir: record(args, "ir"), plan_id },
    { signal, timeoutMs: 60_000 },
  );
  if (!isExecuteResponse(res) || res.plan_id !== plan_id) {
    throw new QueryBridgeError("invalid_response", "unexpected execute response");
  }
  return res;
});

async function readArgs(request: Request): Promise<Args> {
  if (request.method === "GET") return Object.fromEntries(new URL(request.url).searchParams);
  const body = await readBody(request);
  let parsed: unknown;
  try {
    parsed = JSON.parse(body);
  } catch {
    throw new BadRequest("The request is not valid JSON.");
  }
  if (!isRecord(parsed)) throw new BadRequest("The request must be a JSON object.");
  return parsed;
}

async function readBody(request: Request): Promise<string> {
  const chunks: Uint8Array[] = [];
  let size = 0;
  for await (const chunk of request.body ?? []) {
    size += chunk.byteLength;
    if (size > MAX_BODY_BYTES) throw new BadRequest("The request is too large.");
    chunks.push(chunk);
  }
  return Buffer.concat(chunks).toString("utf8");
}

function text(args: Args, key: string): string {
  const v = args[key];
  if (typeof v !== "string" || v === "") throw new BadRequest(`${key} is required.`);
  return v;
}

function record(args: Args, key: string): Record<string, unknown> {
  const v = args[key];
  if (!isRecord(v)) throw new BadRequest(`${key} must be an object.`);
  return v;
}

function isRecord(v: unknown): v is Record<string, unknown> {
  return typeof v === "object" && v !== null && !Array.isArray(v);
}

function fromError(err: unknown): Response {
  if (err instanceof BadRequest) return failure(400, "bad_request", err.message);
  if (err instanceof SetupError) return failure(500, "playground_setup", err.message);
  if (err instanceof ApiError) {
    const message = err.message.slice(err.apiCode.length + 2);
    return failure(err.status, err.apiCode, message, [...err.details], err.requestId);
  }
  if (err instanceof TimeoutError) {
    return failure(504, "timeout", "The gateway did not answer in time.");
  }
  if (err instanceof QueryBridgeError && err.code === "network_error") {
    return failure(
      502,
      "gateway_unreachable",
      "The gateway cannot be reached. Start it with `make up`, or set QB_GATEWAY_URL.",
    );
  }
  if (err instanceof QueryBridgeError && err.code !== "aborted") {
    return failure(502, err.code, "The gateway sent an answer the playground does not understand.");
  }
  if (!(err instanceof QueryBridgeError)) console.error("playground: unexpected error", err);
  return failure(500, "internal_error", "The playground could not handle the request.");
}

function failure(
  status: number,
  code: string,
  message: string,
  details: ErrorBody["details"] = [],
  requestId?: string,
): Response {
  const body: ErrorBody = { code, message, details, ...(requestId && { request_id: requestId }) };
  return json(status, body);
}

function json(status: number, body: unknown): Response {
  return Response.json(body, { status, headers: { "Cache-Control": "no-store" } });
}
