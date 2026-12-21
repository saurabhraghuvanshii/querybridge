import type {
  CompiledQuery,
  Datasource,
  IR,
  OutputColumn,
  PolicyRef,
  SchemaRef,
  Warning,
} from "@querybridge/sdk";

/** What the playground's own routes send to the browser. */

export interface Session {
  engine: string;
  /** Whether queries can be run, and otherwise why not. */
  execution: { enabled: true } | { enabled: false; reason: string };
  datasources: Pick<Datasource, "id" | "name" | "kind">[];
}

/** Error body of every route. */
export interface ErrorBody {
  /** A gateway error code, or one of the playground's own. */
  code: string;
  message: string;
  details: { field: string; reason: string }[];
  request_id?: string;
}

/**
 * Answer of POST /v1/queries/execute (phase 11). The SDK returns `unknown`
 * for it; replace this with the SDK's type once it has one.
 */
export interface ExecuteResponse {
  status: "ok";
  datasource_id: string;
  plan_id: string;
  ir: IR;
  query: CompiledQuery;
  columns: OutputColumn[];
  /** One cell per column. Integers beyond 2^53 and decimals are strings. */
  rows: unknown[][];
  row_count: number;
  /** The result was cut off at a size limit. */
  truncated: boolean;
  duration_ms: number;
  warnings: Warning[];
  schema: SchemaRef;
  policy: PolicyRef;
}

export function isExecuteResponse(v: unknown): v is ExecuteResponse {
  if (typeof v !== "object" || v === null) return false;
  const r = v as Partial<Record<keyof ExecuteResponse, unknown>>;
  return (
    r.status === "ok" &&
    typeof r.plan_id === "string" &&
    Array.isArray(r.columns) &&
    Array.isArray(r.rows) &&
    r.rows.every(Array.isArray) &&
    typeof r.row_count === "number" &&
    typeof r.truncated === "boolean" &&
    typeof r.duration_ms === "number"
  );
}
