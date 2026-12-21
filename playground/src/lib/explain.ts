import type { IRField, IRPredicate, IRRelative, IRScalar, IRStep } from "@querybridge/sdk";
import { operatorLabel } from "./operators.ts";

/** Plain-language form of the predicates the editor shows read-only. */
export function explain(p: IRPredicate): string {
  switch (p.op) {
    case "and":
    case "or":
      return p.args
        .map((a) => (a.op === "and" || a.op === "or" ? `(${explain(a)})` : explain(a)))
        .join(` ${p.op} `);
    case "not":
      return `not (${explain(p.arg)})`;
    case "exists":
      return `has a related row via ${explainPath(p.path)}${p.where ? ` where ${explain(p.where)}` : ""}`;
  }
  const operand = p.field ? explainField(p.field) : p.ref;
  const label = operatorLabel(p.op);
  if ("values" in p) return `${operand} ${label} ${p.values.map(explainValue).join(", ")}`;
  if (!("value" in p)) return `${operand} ${label}`;
  const time = typeof p.value === "object";
  const matchCase = "case_sensitive" in p && p.case_sensitive ? " (match case)" : "";
  return `${operand} ${operatorLabel(p.op, time ? "timestamptz" : undefined)} ${explainValue(p.value)}${matchCase}`;
}

export function explainField(field: IRField): string {
  const steps = field.via ?? [];
  return steps.length === 0 ? field.column : `${field.column} via ${explainPath(steps)}`;
}

function explainPath(steps: readonly IRStep[]): string {
  return steps
    .map((s) => (s.direction === "reverse" ? `${s.relationship} (reverse)` : s.relationship))
    .join(", then ");
}

function explainValue(v: IRScalar | IRRelative): string {
  if (typeof v !== "object") return JSON.stringify(v);
  const { unit, amount } = v.relative;
  if (amount === 0) return `the start of this ${unit}`;
  const n = Math.abs(amount);
  return `the start of the ${unit}, ${n} ${unit}${n === 1 ? "" : "s"} ${amount < 0 ? "ago" : "ahead"}`;
}
