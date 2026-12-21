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
  Adapter,
  AnalyzeRequest,
  AnalyzeResponse,
  ApiErrorCode,
  ApiErrorDetail,
  Datasource,
  DatasourceCreate,
  DatasourceList,
  DatasourceUpdate,
  EffectiveSchema,
  ExecuteRequest,
  ExecuteResponse,
  Execution,
  GenerateRequest,
  GenerateResponse,
  OverridesResponse,
  PolicyDocument,
  PolicyResponse,
  Principal,
  SchemaDiff,
  SchemaOverrides,
  SchemaSnapshot,
  SearchIndexRefresh,
  SearchIndexStatus,
  SnapshotList,
  SnapshotRecord,
  SnapshotWriteResponse,
  ValidateRequest,
  ValidateResponse,
  VocabularyResponse,
  VocabularyTerm,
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
  /**
   * Deadline for `generate()`, which waits on a model. Default 75000 (the
   * gateway's default model budget of 60 s plus headroom); range 1..300000.
   */
  generateTimeoutMs?: number;
  /**
   * Deadline for `execute()`. Default 35000 (the gateway's default of 20 s
   * plus headroom); range 1..300000.
   */
  executeTimeoutMs?: number;
  /**
   * Deadline for `analyze()`. Default 135000 (the gateway's default of 2
   * minutes plus headroom); range 1..300000.
   */
  analyzeTimeoutMs?: number;
  /** Custom fetch (for tests, proxies or instrumentation). Defaults to globalThis.fetch. */
  fetch?: FetchLike;
}

export interface RequestOptions {
  /** Cancels the request when aborted. */
  signal?: AbortSignal;
  /** Overrides the client's deadline for this request (1..300000 ms). */
  timeoutMs?: number;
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
const DEFAULT_GENERATE_TIMEOUT_MS = 75_000;
const DEFAULT_EXECUTE_TIMEOUT_MS = 35_000;
const DEFAULT_ANALYZE_TIMEOUT_MS = 135_000;
/** The gateway's default refresh budget of 2 minutes plus headroom. */
const DEFAULT_REFRESH_TIMEOUT_MS = 135_000;
const MAX_TIMEOUT_MS = 300_000;
// Schema snapshots can be several MiB; bound responses at 8 MiB.
type HttpMethod = "GET" | "POST" | "PATCH" | "PUT";

function dsPath(id: string): string {
  return `/v1/datasources/${encodeURIComponent(id)}`;
}

const MAX_BODY_CHARS = 8 * 1024 * 1024;

const TOKEN_PATTERN = /^qbk_[0-9a-f]{16}\.[A-Za-z0-9_-]{43}$/;
const TENANT_PATTERN = /^[a-z][a-z0-9_]{2,31}$/;
const SUBJECT_PATTERN = /^[A-Za-z0-9._:@|+-]{1,128}$/;
const ROLE_PATTERN = /^[a-z][a-z0-9_.:-]{0,63}$/;

interface RawResponse {
  status: number;
  body: unknown;
  requestId: string | undefined;
  retryAfter: number | undefined;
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
  readonly generateTimeoutMs: number;
  readonly executeTimeoutMs: number;
  readonly analyzeTimeoutMs: number;
  readonly principal: Readonly<Principal> | undefined;
  readonly #fetch: FetchLike;
  readonly #apiKey: string | undefined;
  readonly #options: QueryBridgeClientOptions;

  constructor(options: QueryBridgeClientOptions) {
    this.baseUrl = normaliseBaseUrl(options.baseUrl);
    this.timeoutMs = checkTimeout("timeoutMs", options.timeoutMs ?? DEFAULT_TIMEOUT_MS);
    this.generateTimeoutMs = checkTimeout(
      "generateTimeoutMs",
      options.generateTimeoutMs ?? DEFAULT_GENERATE_TIMEOUT_MS,
    );
    this.executeTimeoutMs = checkTimeout(
      "executeTimeoutMs",
      options.executeTimeoutMs ?? DEFAULT_EXECUTE_TIMEOUT_MS,
    );
    this.analyzeTimeoutMs = checkTimeout(
      "analyzeTimeoutMs",
      options.analyzeTimeoutMs ?? DEFAULT_ANALYZE_TIMEOUT_MS,
    );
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
    const res = await this.#send("GET", "/healthz", undefined, false, options);
    const { status, body } = res;
    if (status !== 200) {
      throw errorFrom(res);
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
    const res = await this.#send("GET", "/readyz", undefined, false, options);
    const { status, body } = res;
    if (status !== 200 && status !== 503) {
      throw errorFrom(res);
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

  /** Lists the datasource kinds the gateway supports and what each can do. */
  async listAdapters(options: RequestOptions = {}): Promise<Adapter[]> {
    const body = await this.#api("GET", "/v1/adapters", undefined, 200, options);
    if (!isRecord(body) || !Array.isArray(body.items)) {
      throw new InvalidResponseError("unexpected adapter list shape");
    }
    return body.items as Adapter[];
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

  /**
   * Generates IR and a parameterized query (or a clarification) from a
   * question. With `options.execute` the gateway also runs the query: check
   * `execution`, which holds the rows or an error. The deadline is then the
   * one of `generate()` plus the one of `execute()`.
   */
  async generate(req: GenerateRequest, options: RequestOptions = {}): Promise<GenerateResponse> {
    const body = await this.#api("POST", "/v1/queries/generate", req, 200, {
      ...options,
      timeoutMs:
        options.timeoutMs ??
        Math.min(
          this.generateTimeoutMs + (req.options?.execute ? this.executeTimeoutMs : 0),
          MAX_TIMEOUT_MS,
        ),
    });
    const res = expectShape<GenerateResponse>(
      body,
      ["status", "datasource_id", "engine"],
      "generate",
    );
    // A caller that asked for rows must not mistake their absence for none.
    if (req.options?.execute && res.status === "ok" && !isExecution(res.execution)) {
      throw new InvalidResponseError("the gateway did not say whether the query ran");
    }
    return res;
  }

  /** Validates (possibly user-edited) IR. Always revalidate edits before use. */
  async validate(req: ValidateRequest, options: RequestOptions = {}): Promise<ValidateResponse> {
    const body = await this.#api("POST", "/v1/queries/validate", req, 200, options);
    return expectShape<ValidateResponse>(body, ["valid", "datasource_id", "issues"], "validate");
  }

  /**
   * Runs validated IR on the datasource. The gateway checks it against the
   * current schema and access policy again; pass `plan_id` to also make sure
   * that it is what was reviewed. Aborting stops the query in the database.
   * Check `truncated` before treating the rows as complete.
   *
   * Rejects with ApiError `execution_disabled` when the gateway, the
   * datasource kind or the datasource does not execute queries; see
   * `whoami().execution_enabled`.
   */
  async execute(req: ExecuteRequest, options: RequestOptions = {}): Promise<ExecuteResponse> {
    const body = await this.#api("POST", "/v1/queries/execute", req, 200, {
      ...options,
      timeoutMs: options.timeoutMs ?? this.executeTimeoutMs,
    });
    const res = expectShape<ExecuteResponse>(
      body,
      ["plan_id", "columns", "rows", "row_count", "truncated"],
      "execute",
    );
    if (!Array.isArray(res.rows) || typeof res.truncated !== "boolean") {
      throw new InvalidResponseError("unexpected execute response shape");
    }
    return res;
  }

  /**
   * Lets a model answer a question in several steps and queries, within the
   * gateway's limits. Running out of a limit is not an error: check `status`.
   * Only `answer.facts` and `answer.computed` come from the gateway;
   * inferences are the model's. Aborting stops the running query.
   *
   * Rejects with ApiError `analysis_disabled` unless the operator turned
   * analyses on; see `whoami().analysis_enabled`.
   */
  async analyze(req: AnalyzeRequest, options: RequestOptions = {}): Promise<AnalyzeResponse> {
    const body = await this.#api("POST", "/v1/analyses", req, 200, {
      ...options,
      timeoutMs: options.timeoutMs ?? this.analyzeTimeoutMs,
    });
    const res = expectShape<AnalyzeResponse>(body, ["status", "queries", "steps"], "analyze");
    if (!isAnalysis(res)) {
      throw new InvalidResponseError("unexpected analyze response shape");
    }
    return res;
  }

  /** Updates a datasource's description and/or introspection credential reference. */
  async updateDatasource(
    id: string,
    patch: DatasourceUpdate,
    options: RequestOptions = {},
  ): Promise<Datasource> {
    const body = await this.#api("PATCH", dsPath(id), patch, 200, options);
    return expectShape<Datasource>(body, ["id", "tenant_id", "name", "mode"], "datasource");
  }

  /**
   * Asks the gateway to introspect the datasource (requires an
   * introspection_credential_ref). Resolves with `created: false` when the
   * schema is unchanged.
   */
  async discoverSchema(
    id: string,
    req: { schemas: string[] },
    options: RequestOptions = {},
  ): Promise<SnapshotWriteResponse> {
    const body = await this.#api("POST", `${dsPath(id)}/schema/discover`, req, [200, 201], options);
    return expectShape<SnapshotWriteResponse>(body, ["created", "snapshot"], "snapshot write");
  }

  /** Uploads a snapshot produced by `querybridge introspect` or written by hand. */
  async uploadSchemaSnapshot(
    id: string,
    snapshot: SchemaSnapshot,
    options: RequestOptions = {},
  ): Promise<SnapshotWriteResponse> {
    const body = await this.#api(
      "POST",
      `${dsPath(id)}/schema/snapshots`,
      snapshot,
      [200, 201],
      options,
    );
    return expectShape<SnapshotWriteResponse>(body, ["created", "snapshot"], "snapshot write");
  }

  /** Lists snapshot versions, newest first. */
  async listSchemaSnapshots(
    id: string,
    page: { limit?: number; cursor?: string } = {},
    options: RequestOptions = {},
  ): Promise<SnapshotList> {
    const qs = new URLSearchParams();
    if (page.limit !== undefined) qs.set("limit", String(page.limit));
    if (page.cursor !== undefined) qs.set("cursor", page.cursor);
    const suffix = qs.size > 0 ? `?${qs.toString()}` : "";
    const body = await this.#api(
      "GET",
      `${dsPath(id)}/schema/snapshots${suffix}`,
      undefined,
      200,
      options,
    );
    if (!isRecord(body) || !Array.isArray(body.items)) {
      throw new InvalidResponseError("unexpected snapshot list shape");
    }
    return body as unknown as SnapshotList;
  }

  /** Gets one snapshot version with its document. */
  async getSchemaSnapshot(
    id: string,
    version: number,
    options: RequestOptions = {},
  ): Promise<SnapshotRecord> {
    if (!Number.isSafeInteger(version) || version < 1) {
      throw new ConfigError("version must be a positive integer");
    }
    const body = await this.#api(
      "GET",
      `${dsPath(id)}/schema/snapshots/${version}`,
      undefined,
      200,
      options,
    );
    return expectShape<SnapshotRecord>(body, ["version", "document"], "snapshot");
  }

  /** Structural diff between versions; `to` defaults to the latest. */
  async diffSchema(
    id: string,
    range: { from: number; to?: number },
    options: RequestOptions = {},
  ): Promise<SchemaDiff> {
    const qs = new URLSearchParams({ from: String(range.from) });
    if (range.to !== undefined) qs.set("to", String(range.to));
    const body = await this.#api(
      "GET",
      `${dsPath(id)}/schema/diff?${qs.toString()}`,
      undefined,
      200,
      options,
    );
    return expectShape<SchemaDiff>(body, ["from", "to", "changed_resources"], "schema diff");
  }

  /** Gets the effective schema: latest snapshot with overrides applied. */
  async getSchema(id: string, options: RequestOptions = {}): Promise<EffectiveSchema> {
    const body = await this.#api("GET", `${dsPath(id)}/schema`, undefined, 200, options);
    return expectShape<EffectiveSchema>(
      body,
      ["snapshot_version", "resources", "issues"],
      "effective schema",
    );
  }

  /** Gets developer overrides (revision 0 when none exist). */
  async getSchemaOverrides(id: string, options: RequestOptions = {}): Promise<OverridesResponse> {
    const body = await this.#api("GET", `${dsPath(id)}/schema/overrides`, undefined, 200, options);
    return expectShape<OverridesResponse>(body, ["revision", "overrides", "issues"], "overrides");
  }

  /**
   * Replaces overrides. `revision` must be the current revision; a concurrent
   * change rejects with ApiError `conflict`.
   */
  async putSchemaOverrides(
    id: string,
    req: { revision: number; overrides: SchemaOverrides },
    options: RequestOptions = {},
  ): Promise<OverridesResponse> {
    const body = await this.#api("PUT", `${dsPath(id)}/schema/overrides`, req, 200, options);
    return expectShape<OverridesResponse>(body, ["revision", "overrides", "issues"], "overrides");
  }

  /** Gets the registered vocabulary (revision 0 when none exists). */
  async getVocabulary(id: string, options: RequestOptions = {}): Promise<VocabularyResponse> {
    const body = await this.#api("GET", `${dsPath(id)}/vocabulary`, undefined, 200, options);
    return expectShape<VocabularyResponse>(body, ["revision", "terms", "issues"], "vocabulary");
  }

  /**
   * Replaces the registered vocabulary. `revision` must be the current
   * revision; a concurrent change rejects with ApiError `conflict`. Refresh
   * the search index afterwards.
   */
  async putVocabulary(
    id: string,
    req: { revision: number; terms: VocabularyTerm[] },
    options: RequestOptions = {},
  ): Promise<VocabularyResponse> {
    const body = await this.#api("PUT", `${dsPath(id)}/vocabulary`, req, 200, options);
    return expectShape<VocabularyResponse>(body, ["revision", "terms", "issues"], "vocabulary");
  }

  /** Gets the access policy (revision 0 and `policy: null` when none exists). */
  async getPolicy(id: string, options: RequestOptions = {}): Promise<PolicyResponse> {
    const body = await this.#api("GET", `${dsPath(id)}/policy`, undefined, 200, options);
    return expectShape<PolicyResponse>(body, ["revision", "policy", "issues"], "policy");
  }

  /**
   * Replaces the access policy, effective with the next request. `revision`
   * must be the current revision; a concurrent change rejects with ApiError
   * `conflict`. Check `issues`: rules that do not fit the schema grant nothing.
   */
  async putPolicy(
    id: string,
    req: { revision: number; policy: PolicyDocument },
    options: RequestOptions = {},
  ): Promise<PolicyResponse> {
    const body = await this.#api("PUT", `${dsPath(id)}/policy`, req, 200, options);
    return expectShape<PolicyResponse>(body, ["revision", "policy", "issues"], "policy");
  }

  /** Compares the search index with the current schema and vocabulary. */
  async getSearchIndex(id: string, options: RequestOptions = {}): Promise<SearchIndexStatus> {
    const body = await this.#api("GET", `${dsPath(id)}/search-index`, undefined, 200, options);
    return expectShape<SearchIndexStatus>(body, ["status", "chunks", "embedded"], "search index");
  }

  /**
   * Embeds new and changed metadata. Can take minutes for a large schema:
   * the default deadline is 135 s. After ApiError `embedding_failed`, call
   * it again to continue.
   */
  async refreshSearchIndex(id: string, options: RequestOptions = {}): Promise<SearchIndexRefresh> {
    const body = await this.#api("POST", `${dsPath(id)}/search-index/refresh`, undefined, 200, {
      ...options,
      timeoutMs: options.timeoutMs ?? DEFAULT_REFRESH_TIMEOUT_MS,
    });
    return expectShape<SearchIndexRefresh>(body, ["status", "computed"], "search index");
  }

  async #api(
    method: HttpMethod,
    path: string,
    payload: unknown,
    expected: number | number[],
    options: RequestOptions,
  ): Promise<unknown> {
    const res = await this.#send(method, path, payload, true, options);
    if (!(Array.isArray(expected) ? expected.includes(res.status) : res.status === expected)) {
      throw errorFrom(res);
    }
    return res.body;
  }

  async #send(
    method: HttpMethod,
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

    const timeoutMs =
      options.timeoutMs === undefined
        ? this.timeoutMs
        : checkTimeout("options.timeoutMs", options.timeoutMs);
    const timeout = AbortSignal.timeout(timeoutMs);
    const signal = options.signal ? AbortSignal.any([options.signal, timeout]) : timeout;
    let response: Response;
    try {
      const init: RequestInit = { method, headers, redirect: "error", signal };
      if (bodyText !== undefined) init.body = bodyText;
      response = await this.#fetch(this.baseUrl + path, init);
    } catch (err) {
      throw classifyFetchError(err, options.signal, timeout, timeoutMs);
    }

    const requestId = response.headers.get("x-request-id") ?? undefined;
    // The gateway sends seconds. A proxy's HTTP date is ignored.
    const wait = response.headers.get("retry-after") ?? "";
    const retryAfter = /^\d{1,9}$/.test(wait) ? Number(wait) : undefined;
    const contentType = response.headers.get("content-type") ?? "";
    if (!contentType.toLowerCase().startsWith("application/json")) {
      await response.body?.cancel().catch(() => {});
      if (response.status >= 200 && response.status < 300) {
        throw new InvalidResponseError("unexpected response content-type");
      }
      return { status: response.status, body: undefined, requestId, retryAfter };
    }
    let text: string;
    try {
      text = await response.text();
    } catch (err) {
      throw classifyFetchError(err, options.signal, timeout, timeoutMs);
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
    return { status: response.status, body, requestId, retryAfter };
  }
}

/** Builds ApiError from an error envelope, or HttpError when there is none. */
function errorFrom({ status, body, requestId, retryAfter }: RawResponse): QueryBridgeError {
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
    return new ApiError(status, e.code as ApiErrorCode, message, details, rid, retryAfter);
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

/** Whether the outcome that `status` announces is there. */
function isAnalysis(res: AnalyzeResponse): boolean {
  switch (res.status) {
    case "completed":
      return (
        isRecord(res.answer) &&
        Array.isArray(res.answer.facts) &&
        Array.isArray(res.answer.computed) &&
        Array.isArray(res.answer.inferences)
      );
    case "clarification_needed":
      return isRecord(res.clarification);
    case "incomplete":
      return isRecord(res.incomplete);
    default:
      return false;
  }
}

function isExecution(v: unknown): v is Execution {
  if (!isRecord(v)) return false;
  if (v.status === "error") return isRecord(v.error) && typeof v.error.code === "string";
  return (
    v.status === "ok" &&
    isRecord(v.result) &&
    Array.isArray(v.result.rows) &&
    typeof v.result.truncated === "boolean"
  );
}

function isRecord(v: unknown): v is Record<string, unknown> {
  return typeof v === "object" && v !== null && !Array.isArray(v);
}

function isStringRecord(v: unknown): v is Record<string, string> {
  return isRecord(v) && Object.values(v).every((x) => typeof x === "string");
}

function checkTimeout(name: string, ms: number): number {
  if (!Number.isInteger(ms) || ms < 1 || ms > MAX_TIMEOUT_MS) {
    throw new ConfigError(`${name} must be an integer between 1 and ${MAX_TIMEOUT_MS}`);
  }
  return ms;
}
