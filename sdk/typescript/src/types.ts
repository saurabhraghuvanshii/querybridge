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

export type Scope =
  | "datasources:read"
  | "datasources:write"
  | "query:generate"
  | "query:execute"
  | "schema:read"
  | "schema:write";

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
  /**
   * Reference to a DSN for gateway-side introspection, in the caller's tenant
   * namespace: `env:QB_DSN_<TENANT>__<NAME>` or `file:<tenant>/<name>`.
   */
  introspection_credential_ref?: string;
  description?: string;
}

/** PATCH body: absent fields are unchanged; `null` clears the reference. */
export interface DatasourceUpdate {
  description?: string;
  introspection_credential_ref?: string | null;
}

export interface Datasource {
  id: string;
  tenant_id: string;
  name: string;
  kind: "postgresql";
  mode: DatasourceMode;
  credential_ref: string | null;
  /** Tenant-namespaced reference the gateway may use to introspect the schema. */
  introspection_credential_ref: string | null;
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
  | "internal_error"
  | "introspection_not_configured"
  | "introspection_failed";

export interface ApiErrorDetail {
  field: string;
  reason: string;
}

// ---- Schema registry (phase 03) ----------------------------------------

export type TypeCategory =
  | "integer"
  | "decimal"
  | "float"
  | "text"
  | "boolean"
  | "date"
  | "timestamp"
  | "timestamptz"
  | "time"
  | "interval"
  | "uuid"
  | "json"
  | "enum"
  | "binary"
  | "other";
export type ResourceKind =
  | "table"
  | "partitioned_table"
  | "view"
  | "materialized_view"
  | "foreign_table";
export type Cardinality = "many_to_one" | "one_to_one";
export type Aggregation = "count" | "sum" | "avg" | "min" | "max";

export interface Capabilities {
  filter: boolean;
  sort: boolean;
  aggregations: Aggregation[];
}
export interface SchemaEnum {
  /** Derived by the server: schema.name. */
  id?: string;
  schema: string;
  name: string;
  values: string[];
}
export interface SchemaColumn {
  name: string;
  position: number;
  type: string;
  category: TypeCategory;
  array: boolean;
  enum?: string;
  nullable: boolean;
  has_default: boolean;
  generated: boolean;
  description: string;
  /** Derived by the server from category/array. */
  capabilities?: Capabilities;
}
export interface SchemaKey {
  name: string;
  columns: string[];
}
export interface SchemaCheck {
  name: string;
  columns: string[];
  expression: string;
}
export interface SchemaIndex {
  name: string;
  columns: string[];
  unique: boolean;
  partial: boolean;
  has_expressions: boolean;
  method: string;
}
export interface SchemaResource {
  id?: string;
  schema: string;
  name: string;
  kind: ResourceKind;
  description: string;
  columns: SchemaColumn[];
  primary_key: SchemaKey | null;
  unique_keys: SchemaKey[];
  checks: SchemaCheck[];
  indexes: SchemaIndex[];
}
export interface Endpoint {
  resource: string;
  columns: string[];
}
export interface SchemaRelationship {
  id?: string;
  name: string;
  from: Endpoint;
  to: Endpoint;
  cardinality?: Cardinality;
  optional?: boolean;
  source: "foreign_key" | "declared";
  description: string;
}
/** Normalized schema document (format qb.schema/v1). Metadata is untrusted data. */
export interface SchemaSnapshot {
  format: "qb.schema/v1";
  source?: { server_version?: string; schemas?: string[] };
  enums: SchemaEnum[];
  resources: SchemaResource[];
  relationships: SchemaRelationship[];
  warnings: string[];
}
export interface SnapshotMeta {
  datasource_id: string;
  version: number;
  content_sha256: string;
  format: string;
  method: "introspection" | "upload";
  resource_count: number;
  relationship_count: number;
  warning_count: number;
  created_by_application: string;
  created_by_subject: string;
  created_at: string;
}
export interface SnapshotRecord extends SnapshotMeta {
  document: SchemaSnapshot;
}
export interface SnapshotWriteResponse {
  /** false when the content equals the latest version (no new version). */
  created: boolean;
  snapshot: SnapshotMeta;
  warnings: string[];
}
export interface SnapshotList {
  items: SnapshotMeta[];
  next_cursor: string | null;
}
export interface ResourceChange {
  id: string;
  changed: string[];
  added_columns: string[];
  removed_columns: string[];
  changed_columns: { name: string; changed: string[] }[];
}
export interface SchemaDiff {
  datasource_id: string;
  from: number;
  to: number;
  from_sha256: string;
  to_sha256: string;
  added_resources: string[];
  removed_resources: string[];
  changed_resources: ResourceChange[];
  added_relationships: string[];
  removed_relationships: string[];
  changed_relationships: string[];
  added_enums: string[];
  removed_enums: string[];
  changed_enums: string[];
}
export interface ColumnOverride {
  description?: string;
  synonyms?: string[];
  hidden?: boolean;
}
export interface ResourceOverride {
  description?: string;
  synonyms?: string[];
  hidden?: boolean;
  columns?: Record<string, ColumnOverride>;
}
export interface DeclaredRelationship {
  name: string;
  from: Endpoint;
  to: Endpoint;
  cardinality: Cardinality;
  description?: string;
}
/** Developer overrides. `hidden` curates retrieval; it is not authorization. */
export interface SchemaOverrides {
  resources?: Record<string, ResourceOverride>;
  relationships?: Record<string, { description?: string; hidden?: boolean }>;
  declared_relationships?: DeclaredRelationship[];
}
export interface Problem {
  path: string;
  reason: string;
}
export interface OverridesResponse {
  datasource_id: string;
  revision: number;
  overrides: SchemaOverrides;
  updated_by_application: string | null;
  updated_by_subject: string | null;
  updated_at: string | null;
  issues: Problem[];
}
export interface EffectiveColumn extends Required<Omit<SchemaColumn, "enum">> {
  enum?: string;
  description_source: "database" | "override";
  synonyms: string[];
}
export interface EffectiveResource extends Omit<Required<SchemaResource>, "columns"> {
  columns: EffectiveColumn[];
  description_source: "database" | "override";
  synonyms: string[];
}
export interface EffectiveRelationship extends Required<SchemaRelationship> {
  description_source: "database" | "override";
}
export interface EffectiveSchema {
  datasource_id: string;
  format: string;
  snapshot_version: number;
  snapshot_sha256: string;
  overrides_revision: number;
  effective_sha256: string;
  enums: SchemaEnum[];
  resources: EffectiveResource[];
  relationships: EffectiveRelationship[];
  issues: Problem[];
}
