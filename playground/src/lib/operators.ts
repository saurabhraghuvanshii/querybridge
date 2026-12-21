import type { SchemaColumn, SchemaEnum, TypeCategory } from "@querybridge/sdk";

/**
 * Which operators the editor offers per column type (docs/ir/README.md,
 * "Capabilities"), and how it turns typed text into literals. This is only
 * for convenience: the gateway decides what is valid.
 */

export type LeafOp =
  | "eq"
  | "ne"
  | "lt"
  | "lte"
  | "gt"
  | "gte"
  | "in"
  | "not_in"
  | "contains"
  | "starts_with"
  | "ends_with"
  | "is_null"
  | "is_not_null";

export type Column = Pick<SchemaColumn, "name" | "category" | "array"> & { enum?: string };

const NULL_CHECKS: readonly LeafOp[] = ["is_null", "is_not_null"];
const EQUALITY: readonly LeafOp[] = ["eq", "ne", "in", "not_in", ...NULL_CHECKS];
const TEXT: readonly LeafOp[] = ["contains", "starts_with", "ends_with"];
const RANGE: readonly LeafOp[] = [
  "eq",
  "ne",
  "lt",
  "lte",
  "gt",
  "gte",
  "in",
  "not_in",
  ...NULL_CHECKS,
];

export function operatorsFor(column: Column): readonly LeafOp[] {
  if (column.array) return NULL_CHECKS;
  switch (column.category) {
    case "json":
    case "binary":
    case "other":
      return NULL_CHECKS;
    case "text":
      return [...EQUALITY.slice(0, 2), ...TEXT, ...EQUALITY.slice(2)];
    case "boolean":
    case "uuid":
    case "enum":
      return EQUALITY;
    default:
      return RANGE;
  }
}

export type Arity = "none" | "one" | "many";

export function arity(op: LeafOp): Arity {
  if (op === "is_null" || op === "is_not_null") return "none";
  return op === "in" || op === "not_in" ? "many" : "one";
}

export function isTextMatch(op: LeafOp): boolean {
  return TEXT.includes(op);
}

const LABELS: Record<LeafOp, string> = {
  eq: "is",
  ne: "is not",
  lt: "is less than",
  lte: "is at most",
  gt: "is more than",
  gte: "is at least",
  in: "is one of",
  not_in: "is none of",
  contains: "contains",
  starts_with: "starts with",
  ends_with: "ends with",
  is_null: "is null",
  is_not_null: "is not null",
};

const TIME_LABELS: Partial<Record<LeafOp, string>> = {
  lt: "is before",
  lte: "is at or before",
  gt: "is after",
  gte: "is at or after",
};

const TIME: readonly TypeCategory[] = ["date", "timestamp", "timestamptz", "time"];

export function operatorLabel(op: LeafOp, category?: TypeCategory): string {
  return (category && TIME.includes(category) && TIME_LABELS[op]) || LABELS[op];
}

export function enumLabels(column: Column, enums: readonly SchemaEnum[]): string[] {
  return enums.find((e) => e.id === column.enum)?.values ?? [];
}

/** What a new value starts as; "" means that the user has to enter one. */
export function defaultValue(column: Column, enums: readonly SchemaEnum[]): string {
  if (column.category === "boolean") return "true";
  if (column.category === "enum") return enumLabels(column, enums)[0] ?? "";
  return "";
}

/**
 * Turns typed text into the literal the gateway expects. Text that does not
 * fit the type is sent as it is, so that the gateway explains the problem.
 */
export function toLiteral(category: TypeCategory, text: string): string | number | boolean {
  switch (category) {
    case "boolean":
      return text === "true" ? true : text === "false" ? false : text;
    case "integer": {
      const n = Number(text);
      return /^-?\d+$/.test(text) && Number.isSafeInteger(n) ? n : text;
    }
    case "float": {
      const n = Number(text);
      return /^-?(\d+\.?\d*|\.\d+)(e[+-]?\d+)?$/i.test(text) && Number.isFinite(n) ? n : text;
    }
    default:
      return text;
  }
}

/** A hint on the expected form, or on why the value cannot be sent. */
export function valueHint(category: TypeCategory, text: string): string | undefined {
  switch (category) {
    case "integer":
      return /^-?\d+$/.test(text) && !Number.isSafeInteger(Number(text))
        ? "Too large: a browser cannot send this number exactly."
        : undefined;
    case "timestamp":
      return "2026-01-31T09:30:00";
    case "timestamptz":
      return "2026-01-31T09:30:00Z, with offset";
    case "time":
      return "09:30:00";
    case "interval":
      return "ISO 8601 duration, e.g. P1DT12H";
    default:
      return undefined;
  }
}
