/**
 * Typed errors raised by the QueryBridge SDK. Every error carries a stable
 * machine-readable `code`; messages are for humans and may change.
 */

import type { ApiErrorCode, ApiErrorDetail } from "./types.js";

export type QueryBridgeErrorCode =
  | "api_error"
  | "invalid_config"
  | "network_error"
  | "timeout"
  | "aborted"
  | "http_error"
  | "invalid_response";

export class QueryBridgeError extends Error {
  readonly code: QueryBridgeErrorCode;

  constructor(code: QueryBridgeErrorCode, message: string, options?: { cause?: unknown }) {
    super(message, options);
    this.name = "QueryBridgeError";
    this.code = code;
  }
}

/** The client was constructed with invalid options. */
export class ConfigError extends QueryBridgeError {
  constructor(message: string) {
    super("invalid_config", message);
    this.name = "ConfigError";
  }
}

/** The request could not reach the gateway (DNS, connection refused, TLS...). */
export class NetworkError extends QueryBridgeError {
  constructor(message: string, cause?: unknown) {
    super("network_error", message, { cause });
    this.name = "NetworkError";
  }
}

/** The client-side deadline elapsed before a response was received. */
export class TimeoutError extends QueryBridgeError {
  readonly timeoutMs: number;

  constructor(timeoutMs: number) {
    super("timeout", `request timed out after ${timeoutMs}ms`);
    this.name = "TimeoutError";
    this.timeoutMs = timeoutMs;
  }
}

/** The caller's AbortSignal cancelled the request. */
export class AbortedError extends QueryBridgeError {
  constructor(cause?: unknown) {
    super("aborted", "request was aborted by the caller", { cause });
    this.name = "AbortedError";
  }
}

/**
 * The gateway rejected the request with a typed error envelope. Branch on
 * `apiCode` (stable), not on `message`.
 */
export class ApiError extends QueryBridgeError {
  readonly status: number;
  readonly apiCode: ApiErrorCode;
  readonly details: readonly ApiErrorDetail[];
  readonly requestId: string | undefined;
  /** How long the gateway asks to wait before trying again, if it said so. */
  readonly retryAfterSeconds: number | undefined;

  constructor(
    status: number,
    apiCode: ApiErrorCode,
    message: string,
    details: readonly ApiErrorDetail[],
    requestId: string | undefined,
    retryAfterSeconds?: number,
  ) {
    super("api_error", `${apiCode}: ${message}`);
    this.name = "ApiError";
    this.status = status;
    this.apiCode = apiCode;
    this.details = details;
    this.requestId = requestId;
    this.retryAfterSeconds = retryAfterSeconds;
  }
}

/** Type guard: is `err` an ApiError, optionally with a specific code? */
export function isApiError(err: unknown, code?: ApiErrorCode): err is ApiError {
  return err instanceof ApiError && (code === undefined || err.apiCode === code);
}

/** The gateway answered with an unexpected HTTP status and no error envelope. */
export class HttpError extends QueryBridgeError {
  readonly status: number;
  readonly requestId: string | undefined;

  constructor(status: number, requestId: string | undefined) {
    super("http_error", `gateway responded with HTTP ${status}`);
    this.name = "HttpError";
    this.status = status;
    this.requestId = requestId;
  }
}

/** The gateway response did not match the expected contract. */
export class InvalidResponseError extends QueryBridgeError {
  constructor(message: string, cause?: unknown) {
    super("invalid_response", message, { cause });
    this.name = "InvalidResponseError";
  }
}
