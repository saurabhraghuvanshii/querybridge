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
  | "analysis:run"
  | "schema:read"
  | "schema:write"
  | "policy:read"
  | "policy:write";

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
  /** Whether this gateway runs analyses (`analyze()`). */
  analysis_enabled: boolean;
}

export type DatasourceMode = "generation_only" | "execution";

/** A datasource kind; `listAdapters()` returns those the gateway supports. */
export type DatasourceKind = "postgresql" | "mongodb" | "efl" | (string & Record<never, never>);

/** What one datasource kind supports (docs/adapters/README.md). */
export interface Adapter {
  kind: DatasourceKind;
  version: string;
  interface: "qb.adapter/v1";
  ir_version: "qb.ir/v1";
  /** `CompiledQuery.dialect` of its queries. */
  dialect: string;
  /** How query text refers to parameter n, e.g. `${n}` for $1, $2, ... */
  placeholder: string;
  capabilities: AdapterCapabilities;
  /** Whether `discoverSchema()` works; otherwise upload a snapshot. */
  schema_discovery: boolean;
  /** Whether this gateway can run queries of this kind (`execute()`). */
  execution: boolean;
}

export interface AdapterCapabilities {
  tenant_scope: boolean;
  /** Row conditions of access policies can be applied. */
  row_filters: boolean;
  rows: boolean;
  aggregates: boolean;
  having: boolean;
  order_by: boolean;
  nulls_first: boolean;
  offset: boolean;
  arrays: boolean;
  case_insensitive: boolean;
  case_sensitive: boolean;
  logic: ("and" | "or" | "not" | "exists")[];
  /** Relationship steps in a field; 0 means none. */
  field_hops: number;
  exists_hops: number;
  /** The column types that can be used at all. */
  types: AdapterTypeSupport[];
}

export interface AdapterTypeSupport {
  category: TypeCategory;
  operators: string[];
  aggregates: string[];
  group: boolean;
  sort: boolean;
  buckets: IRBucket[];
  relative_time: boolean;
}

export interface DatasourceCreate {
  name: string;
  kind: DatasourceKind;
  mode?: DatasourceMode;
  /**
   * Reference to the DSN that queries run with, never a secret; required for
   * and only allowed in execution mode. Same namespace as
   * `introspection_credential_ref`.
   */
  credential_ref?: string;
  /**
   * Reference to a DSN for gateway-side introspection, in the caller's tenant
   * namespace: `env:QB_DSN_<TENANT>__<NAME>` or `file:<tenant>/<name>`.
   */
  introspection_credential_ref?: string;
  /**
   * Column holding the tenant ID in every exposed table. When set, every
   * compiled query is restricted to the authenticated tenant; when absent,
   * queries are unscoped and carry a `not_tenant_scoped` warning.
   */
  tenant_column?: string;
  description?: string;
}

/** PATCH body: absent fields are unchanged; `null` clears the value. */
export interface DatasourceUpdate {
  description?: string;
  introspection_credential_ref?: string | null;
  tenant_column?: string | null;
}

export interface Datasource {
  id: string;
  tenant_id: string;
  name: string;
  kind: DatasourceKind;
  mode: DatasourceMode;
  credential_ref: string | null;
  /** Tenant-namespaced reference the gateway may use to introspect the schema. */
  introspection_credential_ref: string | null;
  /** Tenant-scoping column; null means queries are not tenant scoped. */
  tenant_column: string | null;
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

// ---- Typed query IR qb.ir/v1 (docs/ir/README.md) -------------------------

export const IR_VERSION = "qb.ir/v1" as const;

export interface IRStep {
  relationship: string;
  direction?: "forward" | "reverse";
}

export interface IRField {
  /** To-one relationship steps from the query's resource (max 3). */
  via?: IRStep[];
  column: string;
}

export interface IRSelectItem {
  field: IRField;
  as?: string;
}

export type IRBucket = "hour" | "day" | "week" | "month" | "quarter" | "year";

export interface IRGroupItem {
  field: IRField;
  bucket?: IRBucket;
  as?: string;
}

export type IRAggregate =
  | { fn: "count"; field?: IRField; as: string }
  | { fn: "count_distinct" | "sum" | "avg" | "min" | "max"; field: IRField; as: string };

export type IROrderItem = ({ field: IRField; ref?: never } | { ref: string; field?: never }) & {
  direction?: "asc" | "desc";
  nulls?: "first" | "last";
};

export type IRScalar = string | number | boolean;

export interface IRRelative {
  relative: {
    unit: "minute" | "hour" | "day" | "week" | "month" | "quarter" | "year";
    amount: number;
  };
}

/** Leaf operand: a field (in where) or an output name (in having). */
type IROperand = { field: IRField; ref?: never } | { ref: string; field?: never };

export type IRPredicate =
  | { op: "and" | "or"; args: IRPredicate[] }
  | { op: "not"; arg: IRPredicate }
  | (IROperand & { op: "eq" | "ne" | "lt" | "lte" | "gt" | "gte"; value: IRScalar | IRRelative })
  | (IROperand & { op: "in" | "not_in"; values: IRScalar[] })
  | (IROperand & {
      op: "contains" | "starts_with" | "ends_with";
      value: string;
      case_sensitive?: boolean;
    })
  | (IROperand & { op: "is_null" | "is_not_null" })
  | { op: "exists"; path: IRStep[]; where?: IRPredicate };

/**
 * A qb.ir/v1 query plan. The gateway validates every reference against the
 * datasource's effective schema; always send edits through `validate`.
 */
export interface IR {
  version: typeof IR_VERSION;
  resource: string;
  select?: IRSelectItem[];
  where?: IRPredicate;
  group_by?: IRGroupItem[];
  aggregates?: IRAggregate[];
  having?: IRPredicate;
  order_by?: IROrderItem[];
  limit: number;
  offset?: number;
  timezone?: string;
  extensions?: Record<string, never>;
}

export interface GenerateRequest {
  datasource_id: string;
  question: string;
  options?: {
    max_rows?: number;
    /**
     * Also run the generated query, which nobody has reviewed. Needs the scope
     * `query:execute`. See `GenerateResponse.execution`.
     */
    execute?: boolean;
  };
}

export interface QueryParameter {
  position: number;
  type: string;
  value: unknown;
}

export interface OutputColumn {
  name: string;
  category: TypeCategory;
  array: boolean;
  /** Enum ID (schema.name) when category is "enum". */
  enum?: string;
  nullable: boolean;
}

export interface CompiledQuery {
  /** `postgresql`, `mongodb`, `efl/1` or a custom adapter's dialect. */
  dialect: string;
  /**
   * The query with placeholders only; values are in `parameters`. With a
   * tenant_column, parameter 1 is the authenticated tenant. For `mongodb`
   * use `mongoCommand()` to bind the parameters.
   */
  text: string;
  parameters: QueryParameter[];
  columns: OutputColumn[];
}

export interface Warning {
  /** e.g. simulated_engine, not_tenant_scoped, no_policy, rows_restricted, or an IR warning code. */
  code: string;
  message: string;
  /** JSON pointer into the IR, for IR warnings. */
  path?: string;
}

/** The schema version a plan was validated and compiled against. */
export interface SchemaRef {
  snapshot_version: number;
  snapshot_sha256: string;
  overrides_revision: number;
  effective_sha256: string;
}

/** The access policy an answer was made under. */
export interface PolicyRef {
  revision: number;
  sha256: string;
}

export interface Clarification {
  question: string;
  options: string[];
}

export interface GenerateResponse {
  status: "ok" | "clarification_needed";
  /** `execution` when the request asked to run the query. */
  mode: "generation_only" | "execution";
  datasource_id: string;
  /** `unavailable`, `fake` or `model`. */
  engine: string;
  /**
   * True when produced by the fake engine or the scripted fake model
   * provider. Never treat simulated output as real.
   */
  simulated: boolean;
  ir?: IR;
  query?: CompiledQuery;
  clarification?: Clarification;
  warnings: Warning[];
  schema?: SchemaRef;
  /** Absent when the datasource has no access policy. */
  policy?: PolicyRef;
  /** Present with `query`. */
  plan_id?: string;
  /** Provenance of a model-generated response (model engine only). */
  generation?: Generation;
  /** What ran for this answer, in order. */
  stages: Stage[];
  /** Present if the request asked to run the query and there is one. */
  execution?: Execution;
}

/** One stage of the pipeline. `policy` is absent for a datasource without a policy. */
export interface Stage {
  name:
    | "schema"
    | "retrieval"
    | "generation"
    | "recheck"
    | "validation"
    | "policy"
    | "compilation"
    | "execution";
  duration_ms: number;
}

/**
 * What became of running a generated query. With `error` the plan is still
 * valid as a plan; for `plan_changed` validate it again.
 */
export type Execution =
  | { status: "ok"; result: ResultSet }
  | {
      status: "error";
      error: { code: ApiErrorCode; message: string; details?: ApiErrorDetail[] };
    };

/** Which provider, model and prompt version produced a response. */
export interface Generation {
  provider: string;
  model: string;
  /** Prompt template and answer format version, e.g. `intent/v4`. */
  prompt_version: string;
  /** Provider requests made, including retries. */
  calls: number;
  /** Answers rejected by validation and sent back to the model. */
  repairs: number;
  /** Which metadata the model was given. */
  retrieval?: Retrieval;
}

export interface Retrieval {
  /** `full`: the complete effective schema; `selected`: the best matching part; `overview`: no word matched, so only names and descriptions. */
  schema_scope: "full" | "selected" | "overview";
  /** `lexical`: words only; `hybrid`: words and embeddings. */
  method: "lexical" | "hybrid";
  /** Selected resources, best match first, or the ones named in the overview; empty when the scope is `full`. */
  resources: string[];
  /** Members of `resources` added only because they connect the others or are what those refer to. */
  joined?: string[];
  /** Stored values the question may refer to. */
  vocabulary: VocabularyMatch[];
}

export interface VocabularyMatch {
  /** Canonical ID of (resource, column, value). */
  id: string;
  resource: string;
  column: string;
  value: string;
  match: "value" | "alias" | "similar";
}

export interface ValidateRequest {
  datasource_id: string;
  /** IR to check; typed loosely so edited or untrusted documents can be sent and get `issues`. */
  ir: IR | Record<string, unknown>;
}

export interface ValidationIssue {
  path: string;
  code: string;
  message: string;
}

export interface ValidateResponse {
  valid: boolean;
  datasource_id: string;
  issues: ValidationIssue[];
  warnings: Warning[];
  /** Canonical IR; present only when valid. */
  ir?: IR;
  /** Present only when valid. */
  query?: CompiledQuery;
  schema: SchemaRef;
  /** Absent when the datasource has no access policy. */
  policy?: PolicyRef;
  /** Present only when valid. */
  plan_id?: string;
}

export interface ExecuteRequest {
  datasource_id: string;
  ir: IR | Record<string, unknown>;
  /**
   * From generate or validate: rejects with ApiError `plan_changed` when the
   * query, schema, policy or caller is no longer the reviewed one.
   */
  plan_id?: string;
}

/**
 * One value of a result. Integers and floats are numbers, except integers
 * beyond ±(2^53 - 1), NaN and infinities, which are strings, as are decimals,
 * dates, times, JSON and everything else (docs/api/README.md).
 */
export type Cell = string | number | boolean | null | Cell[];

/** The rows of a query. */
export interface ResultSet {
  /** Describes the cells of each row, in order. */
  columns: OutputColumn[];
  rows: Cell[][];
  row_count: number;
  /** True when the gateway's row or byte cap cut the result short. */
  truncated: boolean;
  duration_ms: number;
}

export interface ExecuteResponse extends ResultSet {
  status: "ok";
  datasource_id: string;
  plan_id: string;
  /** Canonical IR of the query that ran. */
  ir: IR;
  query: CompiledQuery;
  warnings: Warning[];
  schema: SchemaRef;
  policy: PolicyRef;
}

/** Limits of one analysis. `rows` counts over all its queries. */
export interface AnalysisLimits {
  /** Turns of the model. */
  steps: number;
  tool_calls: number;
  queries: number;
  rows: number;
  /** Input and output of every model call. */
  tokens: number;
  timeout_ms: number;
}

export interface AnalyzeRequest {
  datasource_id: string;
  question: string;
  /** Lower than the gateway's maximums; higher values are refused. */
  limits?: Partial<AnalysisLimits>;
}

/**
 * A finished analysis, complete or not. `queries` and `steps` show what was
 * done in each case.
 */
export type AnalyzeResponse = AnalysisRecord &
  (
    | { status: "completed"; answer: AnalysisAnswer }
    | { status: "clarification_needed"; clarification: Clarification }
    | { status: "incomplete"; incomplete: { reason: AnalysisStopReason; message: string } }
  );

export interface AnalysisRecord {
  datasource_id: string;
  /** True for the scripted fake model provider. */
  simulated: boolean;
  queries: AnalysisQuery[];
  steps: AnalysisStep[];
  model: {
    provider: string;
    model: string;
    prompt_version: string;
    /** Whether the model could read row values. */
    rows_shown: boolean;
  };
  limits: AnalysisLimits;
  usage: Omit<AnalysisLimits, "timeout_ms"> & { duration_ms: number };
}

export type AnalysisStopReason =
  | "step_limit"
  | "tool_call_limit"
  | "query_limit"
  | "row_limit"
  | "token_limit"
  | "time_limit"
  | "invalid_output"
  | "model_unavailable"
  | "model_refused"
  | "unanswerable"
  | "canceled";

/** What was observed and calculated, apart from what the model concludes. */
export interface AnalysisAnswer {
  facts: AnalysisFact[];
  computed: AnalysisComputed[];
  /** Text of the model. Show `check` with it. */
  inferences: AnalysisInference[];
}

/** A value of a row. The model chose it and wrote `label`. */
export interface AnalysisFact {
  id: string;
  label: string;
  value: Cell;
  category: TypeCategory;
  /** ID in `queries`. */
  query: string;
  step: number;
  plan_id: string;
  /** Index into the rows of the query, from 0. */
  row: number;
  column: string;
}

/** Calculated by the gateway from facts and earlier computed values. */
export interface AnalysisComputed {
  id: string;
  label: string;
  /** `difference` is second minus first, `ratio` second divided by first. */
  fn: "difference" | "percent_change" | "ratio" | "sum";
  of: string[];
  /** A decimal; null when a value is NULL or the divisor is 0. */
  value: string | null;
}

export interface AnalysisInference {
  text: string;
  /** IDs of facts and computed values. */
  basis: string[];
  /**
   * Whether every number of `text` was found in `basis`, the question or the
   * dates the queries were restricted to. Nothing else is checked.
   */
  check: "supported" | "unsupported" | "no_numbers";
  numbers: {
    text: string;
    status: "observed" | "computed" | "given" | "unsupported";
    ref?: string;
  }[];
}

/** One executed query with the rows that were kept. */
export interface AnalysisQuery {
  id: string;
  step: number;
  /** What the model asked to generate the query from. */
  question?: string;
  plan_id: string;
  ir: IR;
  query: CompiledQuery;
  result: ResultSet;
  warnings: Warning[];
  schema: SchemaRef;
  policy: PolicyRef;
  generation?: Generation;
}

/** One turn of the model. */
export interface AnalysisStep {
  step: number;
  outcome: "tools" | "answer" | "clarification" | "unsupported" | "rejected" | "failed";
  tool_calls: AnalysisToolCall[];
  tokens: number;
  duration_ms: number;
}

/** `tool` and `arguments` are the model's text. */
export interface AnalysisToolCall {
  tool: string;
  arguments: string;
  status: "ok" | "error" | "refused";
  error?: { code: ApiErrorCode | "tool_refused"; message: string; details?: ApiErrorDetail[] };
  plan?: string;
  plan_id?: string;
  query?: string;
  duration_ms: number;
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
  | "analysis_disabled"
  | "policy_required"
  | "tenant_scope_required"
  | "invalid_query"
  | "plan_changed"
  | "engine_unavailable"
  | "service_unavailable"
  | "internal_error"
  | "introspection_not_configured"
  | "introspection_failed"
  | "schema_not_registered"
  | "generation_failed"
  | "generation_timeout"
  | "question_unsupported"
  | "prompt_budget_exceeded"
  | "embedding_failed"
  | "execution_busy"
  | "execution_timeout"
  | "execution_failed"
  | "rate_limited"
  | "generation_busy";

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
  /** When set, the schema is cut down to what the caller may query. */
  policy?: PolicyRef;
}

// ---- Vocabulary and search index (phase 07) -----------------------------

/** Maps words end users say (`aliases`) to a value stored in a column. */
export interface VocabularyTerm {
  /** Derived; always returned, optional in requests. */
  id?: string;
  resource: string;
  column: string;
  /** Exactly as stored in the column. */
  value: string;
  aliases?: string[];
  description?: string;
}

export interface VocabularyResponse {
  datasource_id: string;
  revision: number;
  terms: VocabularyTerm[];
  updated_by_application: string | null;
  updated_by_subject: string | null;
  updated_at: string | null;
  /** Terms the current schema does not support; they are stored but not used. */
  issues: Problem[];
}

export interface SearchIndexStatus {
  datasource_id: string;
  status: "missing" | "stale" | "ready";
  /** Embedding provider, model and dimensions. */
  embedder: string;
  /** Texts the current metadata produces, and how many have an embedding. */
  chunks: number;
  embedded: number;
  /** Metadata versions of the last completed refresh. */
  source: {
    snapshot_version: number;
    overrides_revision: number;
    vocabulary_revision: number;
  } | null;
  refreshed_at: string | null;
}

export interface SearchIndexRefresh extends SearchIndexStatus {
  /** Embeddings computed by this refresh; the rest were reused. */
  computed: number;
}

// ---- Access policy (phase 10) -------------------------------------------

/**
 * Condition on a resource's own columns: an IR predicate in which a value
 * can also be the caller. No relationships and no relative times.
 */
export type PolicyRows =
  | { op: "and" | "or"; args: PolicyRows[] }
  | { op: "not"; arg: PolicyRows }
  | {
      op: "eq" | "ne" | "lt" | "lte" | "gt" | "gte";
      field: { column: string };
      value: IRScalar | PolicyPrincipal;
    }
  | { op: "in" | "not_in"; field: { column: string }; values: (IRScalar | PolicyPrincipal)[] }
  | {
      op: "contains" | "starts_with" | "ends_with";
      field: { column: string };
      value: string | PolicyPrincipal;
      case_sensitive?: boolean;
    }
  | { op: "is_null" | "is_not_null"; field: { column: string } };

export interface PolicyPrincipal {
  principal: "subject" | "tenant";
}

export interface PolicyGrant {
  /** Column names, or `["*"]` for every column, also ones added later. */
  columns: string[];
  /** Exceptions to `["*"]`. */
  except?: string[];
  /** Only these rows; all of the tenant's rows when absent. */
  rows?: PolicyRows;
}

export interface PolicyRule {
  id: string;
  description?: string;
  /** Roles from `Principal.roles`, or `["*"]` for every caller. */
  roles: string[];
  /** Only for these applications (API keys' application IDs). */
  applications?: string[];
  /** Resource ID, or `"*"` for every resource, to what may be read of it. */
  resources: Record<string, PolicyGrant>;
}

export interface PolicyLimits {
  max_rows?: number;
  max_offset?: number;
  max_resources?: number;
  max_conditions?: number;
  /** Resource ID to columns, one of which a query must restrict. */
  require_filter?: Record<string, string[]>;
}

/** Rules only grant; what no rule grants is refused. */
export interface PolicyDocument {
  format: "qb.policy/v1";
  description?: string;
  /** Accept a datasource without a tenant_column. */
  allow_unscoped?: boolean;
  limits?: PolicyLimits;
  rules: PolicyRule[];
}

export interface PolicyResponse {
  datasource_id: string;
  /** 0 when the datasource has no policy. */
  revision: number;
  sha256?: string;
  policy: PolicyDocument | null;
  updated_by_application: string | null;
  updated_by_subject: string | null;
  updated_at: string | null;
  /** What in the policy does not fit the current schema. */
  issues: Problem[];
}
