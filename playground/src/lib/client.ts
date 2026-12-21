import type {
  EffectiveSchema,
  ExecuteResponse,
  GenerateResponse,
  IR,
  ValidateResponse,
} from "@querybridge/sdk";
import type { ErrorBody, Session } from "./contract.ts";

/** Calls to the playground's own routes. The browser never talks to the gateway. */

export class RequestError extends Error {
  readonly body: ErrorBody;

  constructor(body: ErrorBody) {
    super(body.message);
    this.body = body;
  }
}

interface Target {
  user: string;
  datasource_id: string;
}

export const api = {
  session: (user: string, signal: AbortSignal) => get<Session>("session", { user }, signal),
  schema: (target: Target, signal: AbortSignal) =>
    get<EffectiveSchema>("schema", { ...target }, signal),
  generate: (args: Target & { question: string }, signal: AbortSignal) =>
    post<GenerateResponse>("generate", args, signal),
  validate: (args: Target & { ir: IR }, signal: AbortSignal) =>
    post<ValidateResponse>("validate", args, signal),
  execute: (args: Target & { ir: IR; plan_id: string }, signal: AbortSignal) =>
    post<ExecuteResponse>("execute", args, signal),
};

function get<T>(name: string, args: Record<string, string>, signal: AbortSignal): Promise<T> {
  return call(`/api/${name}?${new URLSearchParams(args)}`, { signal });
}

function post<T>(name: string, args: object, signal: AbortSignal): Promise<T> {
  return call(`/api/${name}`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(args),
    signal,
  });
}

async function call<T>(url: string, init: RequestInit): Promise<T> {
  let response: Response;
  let body: unknown;
  try {
    response = await fetch(url, init);
    body = await response.json();
  } catch {
    throw new RequestError({
      code: "playground_unreachable",
      message: "The playground server did not answer. Is it still running?",
      details: [],
    });
  }
  if (!response.ok) throw new RequestError(body as ErrorBody);
  return body as T;
}

export function toErrorBody(err: unknown): ErrorBody {
  if (err instanceof RequestError) return err.body;
  return { code: "internal_error", message: "Something in the playground failed.", details: [] };
}
