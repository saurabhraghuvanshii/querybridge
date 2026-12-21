import type {
  Clarification,
  CompiledQuery,
  ExecuteResponse,
  GenerateResponse,
  Generation,
  IR,
  PolicyRef,
  SchemaRef,
  Stage,
  ValidateResponse,
  ValidationIssue,
  Warning,
} from "@querybridge/sdk";
import type { ErrorBody } from "./contract.ts";
import { type Draft, missing, toDraft } from "./draft.ts";
import type { ResourceInfo } from "./filters.ts";

/** A query as the gateway returned it. Never assembled from the user's edits. */
export interface Plan {
  id: string;
  ir: IR;
  query: CompiledQuery;
  warnings: Warning[];
  schema?: SchemaRef;
  policy?: PolicyRef;
}

/** Where the plan that is being edited came from. */
export interface Origin {
  engine: string;
  simulated: boolean;
  generation?: Generation;
  stages?: Stage[];
}

export type Check =
  /** `plan` is the gateway's answer to exactly what is in `draft`. */
  | { status: "valid" }
  /** Waiting for the gateway; `plan` is still the previous one. */
  | { status: "checking" }
  /** Not sent: these controls are empty. */
  | { status: "incomplete"; controls: string[] }
  | { status: "invalid"; issues: ValidationIssue[] }
  | { status: "failed"; error: ErrorBody };

export type Run =
  | { status: "idle" }
  | { status: "running" }
  | { status: "done"; result: ExecuteResponse }
  /** The gateway refused because the reviewed plan is out of date. */
  | { status: "changed" }
  | { status: "failed"; error: ErrorBody };

export type Answer =
  | { kind: "none" }
  | { kind: "asking" }
  | { kind: "failed"; error: ErrorBody }
  | { kind: "clarification"; clarification: Clarification; origin: Origin }
  | {
      kind: "plan";
      origin: Origin;
      draft: Draft;
      check: Check;
      plan: Plan | undefined;
      run: Run;
    };

/**
 * `turn` numbers the user's latest action. Every request carries the turn it
 * was made for, and an answer to an earlier one is dropped.
 */
export interface State {
  turn: number;
  question: string;
  answer: Answer;
}

export type Action =
  | { type: "reset"; turn: number }
  | { type: "ask"; turn: number; question: string }
  | { type: "answered"; turn: number; response: GenerateResponse; info: ResourceInfo }
  | { type: "ask_failed"; turn: number; error: ErrorBody }
  | { type: "edit"; turn: number; draft: Draft; info: ResourceInfo }
  | { type: "checked"; turn: number; response: ValidateResponse }
  | { type: "check_failed"; turn: number; error: ErrorBody }
  | { type: "run"; turn: number }
  | { type: "ran"; turn: number; result: ExecuteResponse }
  | { type: "run_failed"; turn: number; error: ErrorBody };

export const INITIAL: State = { turn: 0, question: "", answer: { kind: "none" } };

const NOT_UNDERSTOOD: ErrorBody = {
  code: "invalid_response",
  message: "The gateway sent an answer the playground does not understand.",
  details: [],
};

export function reduce(state: State, action: Action): State {
  switch (action.type) {
    case "reset":
      return { ...INITIAL, turn: action.turn };
    case "ask":
      return { turn: action.turn, question: action.question, answer: { kind: "asking" } };
    case "edit":
      return onPlan(state, action.turn, (a) => {
        const controls = missing(action.draft, action.info);
        return {
          ...a,
          draft: action.draft,
          check: controls.length > 0 ? { status: "incomplete", controls } : { status: "checking" },
          plan: controls.length > 0 ? undefined : a.plan,
          run: { status: "idle" },
        };
      });
    case "run":
      return onPlan(state, action.turn, (a) => ({ ...a, run: { status: "running" } }));
  }
  if (action.turn !== state.turn) return state;
  switch (action.type) {
    case "answered":
      return { ...state, answer: toAnswer(action.response, action.info) };
    case "ask_failed":
      return { ...state, answer: { kind: "failed", error: action.error } };
    case "checked":
      return onPlan(state, action.turn, (a) => {
        const { valid, issues } = action.response;
        const plan = valid ? toPlan(action.response) : undefined;
        if (valid && !plan) {
          return { ...a, plan, check: { status: "failed", error: NOT_UNDERSTOOD } };
        }
        return { ...a, plan, check: plan ? { status: "valid" } : { status: "invalid", issues } };
      });
    case "check_failed":
      return onPlan(state, action.turn, (a) => ({
        ...a,
        plan: undefined,
        check: { status: "failed", error: action.error },
      }));
    case "ran":
      return onPlan(state, action.turn, (a) => ({
        ...a,
        run: { status: "done", result: action.result },
      }));
    case "run_failed":
      return onPlan(state, action.turn, (a) => ({
        ...a,
        run:
          action.error.code === "plan_changed"
            ? { status: "changed" }
            : { status: "failed", error: action.error },
      }));
  }
}

type PlanAnswer = Extract<Answer, { kind: "plan" }>;

function onPlan(state: State, turn: number, change: (a: PlanAnswer) => PlanAnswer): State {
  return state.answer.kind === "plan" ? { ...state, turn, answer: change(state.answer) } : state;
}

function toAnswer(res: GenerateResponse, info: ResourceInfo): Answer {
  const origin: Origin = {
    engine: res.engine,
    // Anything but an explicit `false` is shown as simulated.
    simulated: res.simulated !== false,
    ...(res.generation && { generation: res.generation }),
    ...(res.stages && { stages: res.stages }),
  };
  if (res.status === "clarification_needed" && res.clarification) {
    return { kind: "clarification", clarification: res.clarification, origin };
  }
  const plan = toPlan(res);
  if (!plan) return { kind: "failed", error: NOT_UNDERSTOOD };
  return {
    kind: "plan",
    origin,
    draft: toDraft(plan.ir, info),
    check: { status: "valid" },
    plan,
    run: { status: "idle" },
  };
}

function toPlan(res: GenerateResponse | ValidateResponse): Plan | undefined {
  if (!res.ir || !res.query || !res.plan_id) return undefined;
  return {
    id: res.plan_id,
    ir: res.ir,
    query: res.query,
    warnings: res.warnings,
    ...(res.schema && { schema: res.schema }),
    ...(res.policy && { policy: res.policy }),
  };
}
