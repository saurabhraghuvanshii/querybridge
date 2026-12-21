import type { Datasource, ExecuteResponse } from "@querybridge/sdk";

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
