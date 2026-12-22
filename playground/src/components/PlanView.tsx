"use client";

import type { IR } from "@querybridge/sdk";
import { useId, useMemo } from "react";
import type { Session } from "../lib/contract.ts";
import { type Draft, fromDraft, hasInexactNumber, placeIssues } from "../lib/draft.ts";
import { explain, explainField } from "../lib/explain.ts";
import type { ResourceInfo } from "../lib/filters.ts";
import type { Answer, Origin, Plan } from "../lib/state.ts";
import { ErrorNote } from "./ErrorNote.tsx";
import { FilterEditor, type Problems } from "./FilterEditor.tsx";
import { OrderEditor } from "./OrderEditor.tsx";
import { QueryView } from "./QueryView.tsx";
import { Results } from "./Results.tsx";

interface Props {
  answer: Extract<Answer, { kind: "plan" }>;
  info: ResourceInfo;
  sortable: readonly string[];
  execution: Session["execution"];
  onEdit: (draft: Draft) => void;
  onRun: (plan: Plan) => void;
}

export function PlanView({ answer, info, sortable, execution, onEdit, onRun }: Props) {
  const { draft, check, plan, origin } = answer;
  const { problems, rest } = useMemo(() => {
    const issues = check.status === "invalid" ? check.issues : [];
    const { at, rest } = placeIssues(issues, fromDraft(draft, info).pointers);
    const missing = check.status === "incomplete" ? check.controls : [];
    return { problems: { at, missing } satisfies Problems, rest };
  }, [draft, info, check]);
  const inexact = hasInexactNumber(draft.base);

  return (
    <>
      <div className="spans">
        <section className="filters" aria-labelledby="filters-title">
          <h3 id="filters-title">Filters</h3>
          {inexact ? (
            <p className="missing">
              This plan contains a number that a browser cannot hold exactly, so it can be neither
              edited nor run here. Use the SDK or the API for it.
            </p>
          ) : (
            <>
              <FilterEditor
                root={draft.filters}
                info={info}
                problems={problems}
                onChange={(filters) => onEdit({ ...draft, filters })}
              />
              <OrderEditor
                draft={draft}
                sortable={sortable}
                problems={problems}
                onChange={onEdit}
              />
            </>
          )}
          <Unchangeable ir={draft.base} />
        </section>

        <section className="compiled" aria-labelledby="query-title">
          <h3 id="query-title">Compiled query</h3>
          {check.status === "checking" && (
            <p className="missing">
              Checking your change. {plan && "This is still the query from before it."}
            </p>
          )}
          {check.status === "incomplete" && <p>Fill in the empty fields to get a query.</p>}
          {check.status === "invalid" && (
            <>
              <p>The gateway refused this plan, so there is no query. Change the marked parts.</p>
              {rest.length > 0 && (
                <ul className="issues">
                  {rest.map((i) => (
                    <li key={i.path + i.code + i.message}>
                      {i.path !== "" && <code>{i.path}</code>} {i.message} <code>{i.code}</code>
                    </li>
                  ))}
                </ul>
              )}
            </>
          )}
          {check.status === "failed" && (
            <ErrorNote error={check.error}>
              <button type="button" onClick={() => onEdit(draft)}>
                Check again
              </button>
            </ErrorNote>
          )}
          {plan && (
            <>
              <QueryView query={plan.query} />
              <Warnings plan={plan} />
              <details>
                <summary>Plan as IR (JSON)</summary>
                <pre data-testid="ir">
                  <code>{JSON.stringify(plan.ir, null, 2)}</code>
                </pre>
              </details>
            </>
          )}
          <Provenance origin={origin} plan={plan} />
        </section>
      </div>
      <RunSection
        answer={answer}
        execution={execution}
        runnable={check.status === "valid" && !inexact}
        onRun={onRun}
        onReview={() => onEdit(draft)}
      />
    </>
  );
}

/** What the query returns and the parts of the plan that have no controls. */
function Unchangeable({ ir }: { ir: IR }) {
  const outputs = (ir.select ?? []).map((s) => withAlias(explainField(s.field), s.as));
  const groups = (ir.group_by ?? []).map((g) =>
    withAlias(`${explainField(g.field)}${g.bucket ? ` by ${g.bucket}` : ""}`, g.as),
  );
  const aggregates = (ir.aggregates ?? []).map((a) =>
    withAlias(`${a.fn}(${a.field ? explainField(a.field) : "rows"})`, a.as),
  );
  const facts: [string, string | undefined][] = [
    ["Reads", ir.resource],
    ["Returns", outputs.join(", ")],
    ["Groups by", groups.join(", ")],
    ["Calculates", aggregates.join(", ")],
    ["Keeps groups where", ir.having && explain(ir.having)],
    ["Skips rows", ir.offset ? String(ir.offset) : undefined],
    ["Time zone", ir.timezone],
  ];
  return (
    <>
      <h3>Not editable here</h3>
      <dl className="facts">
        {facts.map(
          ([name, value]) =>
            value && (
              <div key={name}>
                <dt>{name}</dt>
                <dd>
                  <code>{value}</code>
                </dd>
              </div>
            ),
        )}
      </dl>
    </>
  );
}

function withAlias(text: string, alias: string | undefined): string {
  return alias === undefined || alias === text ? text : `${text} as ${alias}`;
}

function Warnings({ plan }: { plan: Plan }) {
  // The simulation has its own, much louder mark.
  const warnings = plan.warnings.filter((w) => w.code !== "simulated_engine");
  if (warnings.length === 0) return null;
  return (
    <>
      <h4>Warnings</h4>
      <ul className="warnings">
        {warnings.map((w) => (
          <li key={w.code + w.message}>
            {w.path && <code>{w.path}</code>} {w.message} <code>{w.code}</code>
          </li>
        ))}
      </ul>
    </>
  );
}

function Provenance({ origin, plan }: { origin: Origin; plan: Plan | undefined }) {
  const { generation, engine, simulated, stages } = origin;
  const retrieval = generation?.retrieval;
  const facts: [string, string | undefined][] = [
    ["Engine", `${engine}${simulated ? " (simulated)" : ""}`],
    ["Model", generation && `${generation.model} (${generation.provider})`],
    ["Prompt", generation?.prompt_version],
    ["Model calls", generation && `${generation.calls}, repairs: ${generation.repairs}`],
    [
      "Schema shown",
      retrieval &&
        (retrieval.schema_scope === "full"
          ? "complete"
          : retrieval.schema_scope === "overview"
            ? `only the names of ${retrieval.resources.length} resources, because no word of the question matched`
            : `${retrieval.resources.join(", ")} (${retrieval.method} search)`),
    ],
    [
      "Known values",
      retrieval?.vocabulary.map((v) => `${v.resource}.${v.column} = ${v.value}`).join("; "),
    ],
    ["Schema version", plan?.schema && String(plan.schema.snapshot_version)],
    ["Overrides revision", plan?.schema && String(plan.schema.overrides_revision)],
    ["Policy revision", plan && (plan.policy ? String(plan.policy.revision) : "no policy")],
    ["Plan ID", plan?.id],
    ["Stages", stages?.map((s) => `${s.name} ${s.duration_ms} ms`).join(", ")],
  ];
  return (
    <details>
      <summary>Where this comes from</summary>
      <dl className="facts">
        {facts.map(
          ([name, value]) =>
            value && (
              <div key={name}>
                <dt>{name}</dt>
                <dd>
                  <code>{value}</code>
                </dd>
              </div>
            ),
        )}
      </dl>
    </details>
  );
}

interface RunProps {
  answer: Props["answer"];
  execution: Session["execution"];
  runnable: boolean;
  onRun: (plan: Plan) => void;
  onReview: () => void;
}

function RunSection({ answer, execution, runnable, onRun, onReview }: RunProps) {
  const { plan, run, origin } = answer;
  const title = useId();
  if (!execution.enabled) {
    return (
      <section className="results" aria-labelledby={title}>
        <h3 id={title}>Generation only</h3>
        <p>{execution.reason}</p>
      </section>
    );
  }
  const offered = runnable && plan !== undefined && run.status !== "changed";
  return (
    <section className="results" aria-labelledby="results-title">
      <h3 id="results-title" tabIndex={-1}>
        Results
      </h3>
      {offered ? (
        <p className="actions">
          <button
            type="button"
            id="run"
            className="primary"
            // Not `disabled`: that would take the focus away while the query runs.
            aria-disabled={run.status === "running"}
            onClick={() => run.status !== "running" && onRun(plan)}
          >
            {run.status === "running" ? "Running…" : "Run query"}
          </button>
        </p>
      ) : (
        run.status !== "changed" && (
          <p>You can run the query once the gateway has accepted your changes.</p>
        )
      )}
      {run.status === "changed" && (
        <div className="error" role="alert">
          <p>
            Nothing was run. The schema, the access policy or this user's access has changed since
            the query above was checked. Check it again and review the new query.
          </p>
          <button type="button" id="review" onClick={onReview}>
            Check and review again
          </button>
        </div>
      )}
      {run.status === "failed" && <ErrorNote error={run.error} />}
      {run.status === "done" && <Results result={run.result} simulated={origin.simulated} />}
    </section>
  );
}
