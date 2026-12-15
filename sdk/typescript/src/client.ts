import {
  AbortedError,
  ConfigError,
  HttpError,
  InvalidResponseError,
  NetworkError,
  type QueryBridgeError,
  TimeoutError,
} from "./errors.js";

/** Minimal fetch signature so callers can inject a custom implementation. */
export type FetchLike = (input: string, init: RequestInit) => Promise<Response>;

export interface QueryBridgeClientOptions {
  /** Gateway base URL, e.g. "http://127.0.0.1:8080". Must be http(s), without credentials. */
  baseUrl: string;
  /** Per-request deadline in milliseconds. Default 5000; range 1..300000. */
  timeoutMs?: number;
  /** Custom fetch (for tests, proxies or instrumentation). Defaults to globalThis.fetch. */
  fetch?: FetchLike;
}

export interface RequestOptions {
  /** Cancels the request when aborted. */
  signal?: AbortSignal;
}

/** Response of GET /healthz. */
export interface LivenessStatus {
  status: "ok";
  service: string;
  version: string;
}

/** Normalised result of GET /readyz. A 503 is a valid "not ready" answer, not an error. */
export interface ReadinessStatus {
  ready: boolean;
  status: "ready" | "not_ready";
  checks: Record<string, string>;
}

const DEFAULT_TIMEOUT_MS = 5_000;
const MAX_TIMEOUT_MS = 300_000;
const MAX_BODY_CHARS = 64 * 1024;

/**
 * Client for the QueryBridge gateway. Phase 01 exposes only operational
 * endpoints; query generation APIs arrive with the versioned API contract.
 */
export class QueryBridgeClient {
  readonly baseUrl: string;
  readonly timeoutMs: number;
  readonly #fetch: FetchLike;

  constructor(options: QueryBridgeClientOptions) {
    this.baseUrl = normaliseBaseUrl(options.baseUrl);
    const timeoutMs = options.timeoutMs ?? DEFAULT_TIMEOUT_MS;
    if (!Number.isInteger(timeoutMs) || timeoutMs < 1 || timeoutMs > MAX_TIMEOUT_MS) {
      throw new ConfigError(`timeoutMs must be an integer between 1 and ${MAX_TIMEOUT_MS}`);
    }
    this.timeoutMs = timeoutMs;
    const f = options.fetch ?? globalThis.fetch;
    if (typeof f !== "function") {
      throw new ConfigError("no fetch implementation available; pass options.fetch");
    }
    this.#fetch = f;
  }

  /** Liveness: resolves when the gateway process is serving HTTP. */
  async health(options: RequestOptions = {}): Promise<LivenessStatus> {
    const { status, body, requestId } = await this.#get("/healthz", options);
    if (status !== 200) {
      throw new HttpError(status, requestId);
    }
    if (
      !isRecord(body) ||
      body.status !== "ok" ||
      typeof body.service !== "string" ||
      typeof body.version !== "string"
    ) {
      throw new InvalidResponseError("unexpected /healthz response shape");
    }
    return { status: "ok", service: body.service, version: body.version };
  }

  /** Readiness: reports whether the gateway's dependencies are available. */
  async ready(options: RequestOptions = {}): Promise<ReadinessStatus> {
    const { status, body, requestId } = await this.#get("/readyz", options);
    if (status !== 200 && status !== 503) {
      throw new HttpError(status, requestId);
    }
    if (
      !isRecord(body) ||
      (body.status !== "ready" && body.status !== "not_ready") ||
      !isStringRecord(body.checks)
    ) {
      throw new InvalidResponseError("unexpected /readyz response shape");
    }
    const ready = status === 200;
    if (ready !== (body.status === "ready")) {
      throw new InvalidResponseError("/readyz status code and body disagree");
    }
    return { ready, status: body.status, checks: { ...body.checks } };
  }

  async #get(
    path: string,
    options: RequestOptions,
  ): Promise<{ status: number; body: unknown; requestId: string | undefined }> {
    const timeout = AbortSignal.timeout(this.timeoutMs);
    const signal = options.signal ? AbortSignal.any([options.signal, timeout]) : timeout;

    let response: Response;
    try {
      response = await this.#fetch(this.baseUrl + path, {
        method: "GET",
        headers: { Accept: "application/json" },
        redirect: "error",
        signal,
      });
    } catch (err) {
      throw classifyFetchError(err, options.signal, timeout, this.timeoutMs);
    }

    const requestId = response.headers.get("x-request-id") ?? undefined;
    if (response.status !== 200 && response.status !== 503) {
      // Callers turn other statuses into HttpError; the body is not trusted.
      await response.body?.cancel().catch(() => {});
      return { status: response.status, body: undefined, requestId };
    }
    const contentType = response.headers.get("content-type") ?? "";
    if (!contentType.toLowerCase().startsWith("application/json")) {
      await response.body?.cancel().catch(() => {});
      throw new InvalidResponseError("unexpected response content-type");
    }
    let text: string;
    try {
      text = await response.text();
    } catch (err) {
      throw classifyFetchError(err, options.signal, timeout, this.timeoutMs);
    }
    if (text.length > MAX_BODY_CHARS) {
      throw new InvalidResponseError("response body exceeds size limit");
    }
    let body: unknown;
    try {
      body = JSON.parse(text);
    } catch (err) {
      throw new InvalidResponseError("response body is not valid JSON", err);
    }
    return { status: response.status, body, requestId };
  }
}

function normaliseBaseUrl(raw: string): string {
  if (typeof raw !== "string" || raw.trim() === "") {
    throw new ConfigError("baseUrl is required");
  }
  let url: URL;
  try {
    url = new URL(raw.trim());
  } catch {
    throw new ConfigError("baseUrl must be an absolute URL");
  }
  if (url.protocol !== "http:" && url.protocol !== "https:") {
    throw new ConfigError("baseUrl must use http or https");
  }
  if (url.username !== "" || url.password !== "") {
    throw new ConfigError("baseUrl must not contain credentials");
  }
  if (url.search !== "" || url.hash !== "") {
    throw new ConfigError("baseUrl must not contain a query string or fragment");
  }
  return url.origin + url.pathname.replace(/\/+$/, "");
}

function classifyFetchError(
  err: unknown,
  callerSignal: AbortSignal | undefined,
  timeout: AbortSignal,
  timeoutMs: number,
): QueryBridgeError {
  if (callerSignal?.aborted) {
    return new AbortedError(callerSignal.reason);
  }
  if (timeout.aborted) {
    return new TimeoutError(timeoutMs);
  }
  return new NetworkError("failed to reach the QueryBridge gateway", err);
}

function isRecord(v: unknown): v is Record<string, unknown> {
  return typeof v === "object" && v !== null && !Array.isArray(v);
}

function isStringRecord(v: unknown): v is Record<string, string> {
  return isRecord(v) && Object.values(v).every((x) => typeof x === "string");
}
