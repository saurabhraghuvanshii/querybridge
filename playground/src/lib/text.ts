import type { Answer } from "./state.ts";

/** Adds a clarification to the question, replacing one that was added before. */
export function answerClarification(question: string, option: string, options: string[]): string {
  const previous = options.find((o) => question.endsWith(` (${o})`));
  const base = previous === undefined ? question : question.slice(0, -(previous.length + 3));
  return `${base} (${option})`;
}

/** What a screen reader hears when the state changes. Errors are alerts of their own. */
export function statusText(answer: Answer): string {
  switch (answer.kind) {
    case "asking":
      return "Waiting for the gateway.";
    case "clarification":
      return "The question needs a clarification.";
    case "plan":
      return planStatus(answer);
    default:
      return "";
  }
}

function planStatus({ check, run, origin }: Extract<Answer, { kind: "plan" }>): string {
  if (run.status === "running") return "Running the query.";
  if (run.status === "done") return `Results are ready: ${run.result.row_count} rows.`;
  switch (check.status) {
    case "valid":
      return `${origin.simulated ? "Simulated query" : "Query"} is up to date.`;
    case "checking":
      return "Checking your change.";
    case "incomplete":
      return "A field is empty.";
    case "invalid": {
      const n = check.issues.length;
      return `The gateway refused the plan: ${n} problem${n === 1 ? "" : "s"}.`;
    }
    case "failed":
      return "";
  }
}
