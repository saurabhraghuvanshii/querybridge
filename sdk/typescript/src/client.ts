import {
  AbortedError,
  ApiError,
  ConfigError,
  HttpError,
  InvalidResponseError,
  NetworkError,
  type QueryBridgeError,
  TimeoutError,
} from "./errors.js";
import type {
  ApiErrorCode,
  ApiErrorDetail,
  Datasource,
  DatasourceCreate,
  DatasourceList,
  ExecuteRequest,
  GenerateRequest,
  GenerateResponse,
  Principal,
  ValidateRequest,
  ValidateResponse,
  WhoAmI,
} from "./types.js";

/** Minimal fetch signature so callers can inject a custom implementation. */
export type FetchLike = (input: string, init: RequestInit) => Promise<Response>;

export interface QueryBridgeClientOptions {
  /** Gateway base URL, e.g. "http://127.0.0.1:8080". Must be http(s), without credentials. */
  baseUrl: string;
  /**
   * Server-side API key (`qbk_<id>.<secret>`). Required for /v1 endpoints.
   * Never ship it to browsers: the constructor refuses to run with a key in
   * a browser-like environment.
   */
  apiKey?: string;
  /** Default end-user principal. Use `forPrincipal()` to act for other users. */
  principal?: Principal;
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

/** API major version this SDK speaks. */
export const API_VERSION = "1";

const DEFAULT_TIMEOUT_MS = 5_000;
const MAX_TIMEOUT_MS = 300_000;
const MAX_BODY_CHARS = 1024 * 1024;

const TOKEN_PATTERN = /^qbk_[0-9a-f]{16}\.[A-Za-z0-9_-]{43}$/;
const TENANT_PATTERN = /^[a-z][a-z0-9_]{2,31}$/;
const SUBJECT_PATTERN = /^[A-Za-z0-9._:@|+-]{1,128}$/;
const ROLE_PATTERN = /^[a-z][a-z0-9_.:-]{0,63}$/;

interface RawResponse {
  status: number;
  body: unknown;
  requestId: string | undefined;
}

/**
 * Client for the QueryBridge gateway. Intended for the integrating
 * application's server: it holds an API key and asserts the end user's
 * principal on every request. Tenant and identity are never sent in request
 * bodies.
 */
export class QueryBridgeClient {
  readonly baseUrl: string;
  readonly timeoutMs: number;
  readonly principal: Readonly<Principal> | undefined;
  readonly #fetch: FetchLike;
  readonly #apiKey: string | undefined;
  readonly #options: QueryBridgeClientOptions;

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
    if (options.apiKey !== undefined) {
      if (isBrowserLike()) {
        throw new ConfigError(
          "refusing to use an API key in a browser; call QueryBridge from your server",
        );
      }
      if (!TOKEN_PATTERN.test(options.apiKey)) {
        throw new ConfigError("apiKey is not a valid QueryBridge API key");
      }
    }
    this.#apiKey = options.apiKey;
    this.principal = options.principal ? validatePrincipal(options.principal) : undefined;
    this.#options = options;
  }

  /** Returns a client that acts for `principal`, sharing configuration and key. */
  forPrincipal(principal: Principal): QueryBridgeClient {
    return new QueryBridgeClient({ ...this.#options, principal });
  }

  /** Liveness: resolves when the gateway process is serving HTTP. */
  async health(options: RequestOptions = {}): Promise<LivenessStatus> {
    const { status, body, requestId } = await this.#send(
      "GET",
      "/healthz",
      undefined,
      false,
      options,
    );
    if (status !== 200) {
      throw errorFrom(status, body, requestId);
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
    const { status, body, requestId } = await this.#send(
      "GET",
      "/readyz",
      undefined,
      false,
      options,
    );
    if (status !== 200 && status !== 503) {
      throw errorFrom(status, body, requestId);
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

  /** Returns the principal as the gateway derived it from the API key and headers. */
  async whoami(options: RequestOptions = {}): Promise<WhoAmI> {
    const body = await this.#api("GET", "/v1/whoami", undefined, 200, options);
    return expectShape<WhoAmI>(body, ["application_id", "tenant", "subject"], "whoami");
  }

  /** Registers a datasource for the principal's tenant. */
  async createDatasource(
    input: DatasourceCreate,
    options: RequestOptions = {},
  ): Promise<Datasource> {
    const body = await this.#api("POST", "/v1/datasources", input, 201, options);
    return expectShape<Datasource>(body, ["id", "tenant_id", "name", "mode"], "datasource");
  }

  /** Lists one page of the tenant's datasources. */
  async listDatasources(
    page: { limit?: number; cursor?: string } = {},
    options: RequestOptions = {},
  ): Promise<DatasourceList> {
    const qs = new URLSearchParams();
    if (page.limit !== undefined) qs.set("limit", String(page.limit));
    if (page.cursor !== undefined) qs.set("cursor", page.cursor);
    const suffix = qs.size > 0 ? `?${qs.toString()}` : "";
    const body = await this.#api("GET", `/v1/datasources${suffix}`, undefined, 200, options);
    if (!isRecord(body) || !Array.isArray(body.items)) {
      throw new InvalidResponseError("unexpected datasource list shape");
    }
    return body as unknown as DatasourceList;
  }

  /** Gets one datasource of the principal's tenant. */
  async getDatasource(id: string, options: RequestOptions = {}): Promise<Datasource> {
    const body = await this.#api(
      "GET",
      `/v1/datasources/${encodeURIComponent(id)}`,
      undefined,
      200,
      options,
    );
    return expectShape<Datasource>(body, ["id", "tenant_id", "name", "mode"], "datasource");
  }

  /** Generates IR and a parameterized query (or a clarification) from a question. */
  async generate(req: GenerateRequest, options: RequestOptions = {}): Promise<GenerateResponse> {
    const body = await this.#api("POST", "/v1/queries/generate", req, 200, options);
    return expectShape<GenerateResponse>(body, ["status", "datasource_id", "engine"], "generate");
  }

  /** Validates (possibly user-edited) IR. Always revalidate edits before use. */
  async validate(req: ValidateRequest, options: RequestOptions = {}): Promise<ValidateResponse> {
    const body = await this.#api("POST", "/v1/queries/validate", req, 200, options);
    return expectShape<ValidateResponse>(body, ["datasource_id", "engine"], "validate");
  }

  /**
   * Requests execution of validated IR. While the gateway runs in
   * generation-only mode this always rejects with ApiError `execution_disabled`.
   */
  async execute(req: ExecuteRequest, options: RequestOptions = {}): Promise<unknown> {
    return this.#api("POST", "/v1/queries/execute", req, 200, options);
  }

  async #api(
    method: "GET" | "POST",
    path: string,
    payload: unknown,
    expected: number,
    options: RequestOptions,
  ): Promise<unknown> {
    const { status, body, requestId } = await this.#send(method, path, payload, true, options);
    if (status !== expected) {
      throw errorFrom(status, body, requestId);
    }
    return body;
  }

  async #send(
    method: "GET" | "POST",
    path: string,
    payload: unknown,
    authenticated: boolean,
    options: RequestOptions,
  ): Promise<RawResponse> {
    const headers: Record<string, string> = { Accept: "application/json" };
    if (authenticated) {
      if (this.#apiKey === undefined) {
        throw new ConfigError("apiKey is required for /v1 endpoints");
      }
      if (this.principal === undefined) {
        throw new ConfigError(
          "a principal is required; pass options.principal or use forPrincipal()",
        );
      }
      headers.Authorization = `Bearer ${this.#apiKey}`;
      headers["QB-Tenant"] = this.principal.tenant;
      headers["QB-Subject"] = this.principal.subject;
      if (this.principal.roles && this.principal.roles.length > 0) {
        headers["QB-Roles"] = this.principal.roles.join(",");
      }
      headers["QB-API-Version"] = API_VERSION;
    }
    let bodyText: string | undefined;
    if (payload !== undefined) {
      headers["Content-Type"] = "application/json";
      bodyText = JSON.stringify(payload);
    }

    const timeout = AbortSignal.timeout(this.timeoutMs);
    const signal = options.signal ? AbortSignal.any([options.signal, timeout]) : timeout;
    let response: Response;
    try {
      const init: RequestInit = { method, headers, redirect: "error", signal };
      if (bodyText !== undefined) init.body = bodyText;
      response = await this.#fetch(this.baseUrl + path, init);
    } catch (err) {
      throw classifyFetchError(err, options.signal, timeout, this.timeoutMs);
    }

    const requestId = response.headers.get("x-request-id") ?? undefined;
    const contentType = response.headers.get("content-type") ?? "";
    if (!contentType.toLowerCase().startsWith("application/json")) {
      await response.body?.cancel().catch(() => {});
      if (response.status >= 200 && response.status < 300) {
        throw new InvalidResponseError("unexpected response content-type");
      }
      return { status: response.status, body: undefined, requestId };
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
      if (response.status >= 200 && response.status < 300) {
        throw new InvalidResponseError("response body is not valid JSON", err);
      }
      body = undefined;
    }
    return { status: response.status, body, requestId };
  }
}

/** Builds ApiError from an error envelope, or HttpError when there is none. */
function errorFrom(status: number, body: unknown, requestId: string | undefined): QueryBridgeError {
  if (isRecord(body) && isRecord(body.error) && typeof body.error.code === "string") {
    const e = body.error;
    const details: ApiErrorDetail[] = Array.isArray(e.details)
      ? e.details.filter(
          (d): d is ApiErrorDetail =>
            isRecord(d) && typeof d.field === "string" && typeof d.reason === "string",
        )
      : [];
    const rid = typeof e.request_id === "string" ? e.request_id : requestId;
    const message = typeof e.message === "string" ? e.message : "request failed";
    return new ApiError(status, e.code as ApiErrorCode, message, details, rid);
  }
  return new HttpError(status, requestId);
}

function validatePrincipal(p: Principal): Readonly<Principal> {
  if (!isRecord(p) || typeof p.tenant !== "string" || !TENANT_PATTERN.test(p.tenant)) {
    throw new ConfigError("principal.tenant must match ^[a-z][a-z0-9_]{2,31}$");
  }
  if (typeof p.subject !== "string" || !SUBJECT_PATTERN.test(p.subject)) {
    throw new ConfigError("principal.subject must be 1-128 chars of [A-Za-z0-9._:@|+-]");
  }
  const roles = p.roles ?? [];
  if (!Array.isArray(roles) || roles.length > 32 || !roles.every((r) => ROLE_PATTERN.test(r))) {
    throw new ConfigError(
      "principal.roles must be at most 32 roles matching ^[a-z][a-z0-9_.:-]{0,63}$",
    );
  }
  return Object.freeze({ tenant: p.tenant, subject: p.subject, roles: Object.freeze([...roles]) });
}

function isBrowserLike(): boolean {
  const g = globalThis as { document?: unknown; window?: unknown };
  return typeof g.document !== "undefined" && typeof g.window !== "undefined";
}

function expectShape<T>(body: unknown, required: string[], what: string): T {
  if (!isRecord(body) || !required.every((k) => k in body)) {
    throw new InvalidResponseError(`unexpected ${what} response shape`);
  }
  return body as T;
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
