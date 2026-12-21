import assert from "node:assert/strict";
import { describe, test } from "node:test";
import type { GenerateResponse, IR, ValidateResponse } from "@querybridge/sdk";
import { explain } from "../src/lib/explain.ts";
import { splitQuery } from "../src/lib/query-text.ts";
import { type Action, INITIAL, reduce, type State } from "../src/lib/state.ts";
import { answerClarification } from "../src/lib/text.ts";

const info = {
  columns: [{ name: "id", category: "integer" as const, array: false }],
  enums: [],
};
const ir = (limit: number): IR => ({
  version: "qb.ir/v1",
  resource: "s.t",
  select: [{ field: { column: "id" } }],
  limit,
});
const answer = (limit: number) => ({
  datasource_id: "ds",
  ir: ir(limit),
  query: { dialect: "postgresql", text: `LIMIT ${limit}`, parameters: [], columns: [] },
  plan_id: `p${limit}`,
  warnings: [],
});
const generated = (extra: object = {}) =>
  ({
    status: "ok",
    engine: "model",
    simulated: false,
    ...answer(1),
    ...extra,
  }) as unknown as GenerateResponse;
const checked = (limit: number, extra: object = {}) =>
  ({ valid: true, issues: [], ...answer(limit), ...extra }) as unknown as ValidateResponse;
const error = (code: string) => ({ code, message: code, details: [] });

const play = (actions: Action[], from: State = INITIAL) => actions.reduce(reduce, from);
const planned = play([
  { type: "ask", turn: 1, question: "q" },
  { type: "answered", turn: 1, response: generated(), info },
]);
function planOf(state: State) {
  assert.equal(state.answer.kind, "plan");
  return state.answer as Extract<State["answer"], { kind: "plan" }>;
}
const edit = (turn: number, limit: string): Action => ({
  type: "edit",
  turn,
  info,
  draft: { ...planOf(planned).draft, limit },
});

describe("stale answers", () => {
  test("only the answer to the last edit counts, whatever the order", () => {
    const state = play(
      [
        edit(2, "2"),
        edit(3, "3"),
        { type: "checked", turn: 3, response: checked(3) },
        { type: "checked", turn: 2, response: checked(2) },
        { type: "check_failed", turn: 2, error: error("timeout") },
      ],
      planned,
    );
    assert.equal(planOf(state).plan?.id, "p3");
    assert.equal(planOf(state).check.status, "valid");
  });

  test("an old question, an old run and another user cannot come back", () => {
    const asked = play([{ type: "ask", turn: 2, question: "new" }], planned);
    assert.equal(reduce(asked, { type: "answered", turn: 1, response: generated(), info }), asked);
    const edited = play([{ type: "run", turn: 2 }, edit(3, "5")], planned);
    const late = reduce(edited, { type: "run_failed", turn: 2, error: error("plan_changed") });
    assert.equal(late, edited);
    assert.equal(planOf(edited).run.status, "idle");
    const reset = reduce(planned, { type: "reset", turn: 9 });
    assert.equal(reduce(reset, { type: "checked", turn: 1, response: checked(1) }), reset);
  });
});

describe("the shown query", () => {
  test("is gone when the edit is refused, incomplete or cannot be checked", () => {
    const issues = [{ path: "/limit", code: "out_of_range", message: "" }];
    const refused = play(
      [edit(2, "0"), { type: "checked", turn: 2, response: checked(0, { valid: false, issues }) }],
      planned,
    );
    assert.equal(planOf(refused).plan, undefined);
    assert.deepEqual(planOf(refused).check, { status: "invalid", issues });
    const incomplete = play([edit(2, "")], planned);
    assert.equal(planOf(incomplete).plan, undefined);
    assert.deepEqual(planOf(incomplete).check, { status: "incomplete", controls: ["limit"] });
    const failed = play(
      [edit(2, "2"), { type: "check_failed", turn: 2, error: error("timeout") }],
      planned,
    );
    assert.equal(planOf(failed).plan, undefined);
  });

  test("a valid answer without a query is not trusted", () => {
    const state = play(
      [edit(2, "2"), { type: "checked", turn: 2, response: checked(2, { query: undefined }) }],
      planned,
    );
    assert.equal(planOf(state).plan, undefined);
    assert.equal(planOf(state).check.status, "failed");
    const asked = play([
      { type: "ask", turn: 1, question: "q" },
      { type: "answered", turn: 1, response: generated({ plan_id: undefined }), info },
    ]);
    assert.equal(asked.answer.kind, "failed");
  });

  test("plan_changed asks for a review instead of showing an error", () => {
    const state = play(
      [
        { type: "run", turn: 2 },
        { type: "run_failed", turn: 2, error: error("plan_changed") },
      ],
      planned,
    );
    assert.deepEqual(planOf(state).run, { status: "changed" });
  });

  test("its parts join to the original text", () => {
    const text = 'SELECT t0."id" FROM "a FROM b" AS t0 WHERE t0."x" = $1::text AND $12 LIMIT $2';
    for (const dialect of ["postgresql", "mongodb", "efl/1", "other"]) {
      const lines = splitQuery({ dialect, text, parameters: [], columns: [] });
      assert.equal(
        lines
          .flat()
          .map((p) => p.text)
          .join(""),
        text,
      );
    }
    const marked = splitQuery({ dialect: "postgresql", text, parameters: [], columns: [] })
      .flat()
      .filter((p) => p.parameter);
    assert.deepEqual(
      marked.map((p) => p.text),
      ["$1", "$12", "$2"],
    );
  });
});

test("everything that is not explicitly live is simulated", () => {
  for (const [simulated, expected] of [
    [false, false],
    [true, true],
    [undefined, true],
    ["no", true],
  ]) {
    const state = play([
      { type: "ask", turn: 1, question: "q" },
      { type: "answered", turn: 1, response: generated({ simulated }), info },
    ]);
    assert.equal(planOf(state).origin.simulated, expected);
  }
});

test("a second clarification replaces the first", () => {
  assert.equal(answerClarification("revenue", "USD", ["USD", "EUR"]), "revenue (USD)");
  assert.equal(answerClarification("revenue (USD)", "EUR", ["USD", "EUR"]), "revenue (EUR)");
});

test("read-only conditions are explained in words", () => {
  const via = [{ relationship: "r", direction: "reverse" as const }];
  assert.equal(
    explain({
      op: "and",
      args: [
        { op: "gte", field: { column: "at" }, value: { relative: { unit: "day", amount: -30 } } },
        {
          op: "or",
          args: [
            { op: "exists", path: via, where: { op: "is_null", field: { column: "x" } } },
            { op: "in", field: { column: "tier", via }, values: ["a", 1] },
          ],
        },
      ],
    }),
    'at is at or after the start of the day, 30 days ago and (has a related row via r (reverse) where x is null or tier via r (reverse) is one of "a", 1)',
  );
});
