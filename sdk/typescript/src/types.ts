/**
 * Types mirroring api/openapi.yaml (API v1, draft). Keep in sync with the
 * spec; the integration suite exercises them against a real gateway.
 */

/** End-user identity asserted by the integrating application's server. */
export interface Principal {
  /** Tenant of the end user; must be bound to the API key. */
  tenant: string;
  /** Opaque end-user identifier. */
  subject: string;
  /** Optional roles passed to the policy engine. */
  roles?: readonly string[];
}

export type Scope = "datasources:read" | "datasources:write" | "query:generate" | "query:execute";

export interface WhoAmI {
  application_id: string;
  key_id: string;
  tenant: string;
  subject: string;
  roles: string[];
  scopes: Scope[];
  api_version: "1";
  engine: string;
  execution_enabled: boolean;
}

export type DatasourceMode = "generation_only" | "execution";

export interface DatasourceCreate {
  name: string;
  kind: "postgresql";
  mode?: DatasourceMode;
  /** Credential reference (env:/file:/vault:) — never a secret. Execution mode only. */
  credential_ref?: string;
  description?: string;
}

export interface Datasource {
  id: string;
  tenant_id: string;
  name: string;
  kind: "postgresql";
  mode: DatasourceMode;
  credential_ref: string | null;
  description: string;
  created_by_application: string;
  created_by_subject: string;
  created_at: string;
  updated_at: string;
}

export interface DatasourceList {
  items: Datasource[];
  next_cursor: string | null;
}

/** Provisional IR: only `version` is contractual until the typed IR (phase 04). */
export type IR = { version: string } & Record<string, unknown>;

export interface GenerateRequest {
  datasource_id: string;
  question: string;
  options?: { max_rows?: number };
}

export interface QueryParameter {
  position: number;
  type: string;
  value: unknown;
}

export interface CompiledQuery {
  dialect: "postgresql";
  /** Query text with positional placeholders only; values are in `parameters`. */
  text: string;
  parameters: QueryParameter[];
}

export interface Warning {
  code: string;
  message: string;
}

export interface Clarification {
  question: string;
  options: string[];
}

export interface GenerateResponse {
  status: "ok" | "clarification_needed";
  mode: "generation_only";
  datasource_id: string;
  engine: string;
  /** True when produced by the fake engine. Never treat simulated output as real. */
  simulated: boolean;
  ir?: IR;
  query?: CompiledQuery;
  clarification?: Clarification;
  warnings: Warning[];
}

export interface ValidateRequest {
  datasource_id: string;
  ir: IR;
}

export interface ValidationIssue {
  path: string;
  code: string;
  message: string;
}

export interface ValidateResponse {
  valid: boolean;
  datasource_id: string;
  engine: string;
  simulated: boolean;
  issues: ValidationIssue[];
  query?: CompiledQuery;
}

export interface ExecuteRequest {
  datasource_id: string;
  ir: IR;
}

export type ApiErrorCode =
  | "invalid_request"
  | "forbidden_field"
  | "unauthenticated"
  | "invalid_principal"
  | "tenant_not_allowed"
  | "insufficient_scope"
  | "not_found"
  | "method_not_allowed"
  | "conflict"
  | "payload_too_large"
  | "unsupported_media_type"
  | "unsupported_api_version"
  | "execution_disabled"
  | "engine_unavailable"
  | "service_unavailable"
  | "internal_error";

export interface ApiErrorDetail {
  field: string;
  reason: string;
}
