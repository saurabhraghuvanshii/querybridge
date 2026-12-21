"use client";

import { type FormEvent, useEffect, useRef, useState } from "react";
import type { Session } from "../lib/contract.ts";
import { answerClarification, statusText } from "../lib/text.ts";
import type { DemoUser } from "../server/users.ts";
import { ErrorNote } from "./ErrorNote.tsx";
import { PlanView } from "./PlanView.tsx";
import { SchemaBrowser } from "./SchemaBrowser.tsx";
import { usePlayground } from "./usePlayground.ts";

const EXAMPLES = ["The 10 most recent orders", "Customers", "Total revenue last month"];
const NO_EXECUTION: Session["execution"] = { enabled: false, reason: "" };

export function Playground({ users, firstUser }: { users: DemoUser[]; firstUser: DemoUser }) {
  const pg = usePlayground(firstUser.id);
  const { state, session, schema, datasource } = pg;
  const { answer } = state;
  const [question, setQuestion] = useState("");
  const user = users.find((u) => u.id === pg.user) ?? firstUser;

  const ask = (q: string) => {
    if (q.trim() === "" || schema.status !== "ready") return;
    setQuestion(q);
    void pg.ask(q.trim());
  };
  const submit = (e: FormEvent) => {
    e.preventDefault();
    ask(question);
  };

  useAnswerFocus(answer);

  const engine = session.status === "ready" ? session.value.engine : undefined;
  const origin = "origin" in answer ? answer.origin : undefined;
  // Marked before the first question as well, if the engine is known to be the fake one.
  const simulated = origin ? origin.simulated : engine === "fake";
  const resource =
    schema.status === "ready" && answer.kind === "plan"
      ? schema.value.resources.find((r) => r.id === answer.draft.base.resource)
      : undefined;

  return (
    <>
      <header>
        <div className="top">
          <h1>
            <span className="wordmark">QueryBridge</span> playground
          </h1>
          <div className="who">
            <label htmlFor="user">Acting as</label>
            <select
              id="user"
              value={pg.user}
              onChange={(e) => {
                setQuestion("");
                pg.chooseUser(e.target.value);
              }}
            >
              {users.map((u) => (
                <option key={u.id} value={u.id}>
                  {u.name}, {u.description}
                </option>
              ))}
            </select>
            {datasource && (
              <>
                <label htmlFor="datasource">Datasource</label>
                <select
                  id="datasource"
                  value={datasource.id}
                  onChange={(e) => pg.chooseDatasource(e.target.value)}
                >
                  {pg.datasources.map((d) => (
                    <option key={d.id} value={d.id}>
                      {d.name} ({d.kind})
                    </option>
                  ))}
                </select>
              </>
            )}
          </div>
        </div>
        {simulated && (
          <div className="simulated" role="note" aria-label="Simulated mode">
            <p>
              <strong>Simulated.</strong> No real model reads your question. The gateway makes up a
              plan for testing.
            </p>
          </div>
        )}
        {!simulated && engine !== undefined && (
          <div
            className="live"
            role="note"
            aria-label={origin ? "Live mode" : "Mode not known yet"}
          >
            <p>
              {origin ? (
                <>
                  <strong>Live.</strong> A model read your question and the schema.
                  {origin.generation && ` Model: ${origin.generation.model}.`}
                </>
              ) : engine === "unavailable" ? (
                "This gateway has no engine to answer questions."
              ) : (
                "Each answer says here whether it is live or simulated."
              )}
            </p>
          </div>
        )}
      </header>

      <p className="visually-hidden" role="status">
        {statusText(answer)}
      </p>

      <div className="layout">
        <main>
          <form onSubmit={submit} id="ask">
            <label htmlFor="question">What do you want to know?</label>
            <div className="ask">
              <textarea
                id="question"
                rows={2}
                maxLength={2000}
                value={question}
                onChange={(e) => setQuestion(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === "Enter" && !e.shiftKey && !e.nativeEvent.isComposing) submit(e);
                }}
                aria-describedby="question-hint"
              />
              <button type="submit" className="primary">
                Ask
              </button>
            </div>
            <p className="quiet" id="question-hint">
              Enter asks. Shift and Enter starts a new line.
            </p>
          </form>

          {session.status === "failed" && <ErrorNote error={session.error} />}
          {session.status === "ready" && !datasource && (
            <div className="empty">
              <h2>No datasource yet</h2>
              <p>
                Run <code>make playground-setup</code> to register the synthetic shop, then reload.
              </p>
            </div>
          )}

          {answer.kind === "none" && schema.status === "ready" && (
            <div className="empty">
              <h2>Ask something about the synthetic shop</h2>
              <p className="actions">
                {EXAMPLES.map((q) => (
                  <button type="button" key={q} onClick={() => ask(q)}>
                    {q}
                  </button>
                ))}
              </p>
            </div>
          )}
          {answer.kind === "asking" && <p className="empty">Waiting for the gateway…</p>}
          {answer.kind === "failed" && <ErrorNote error={answer.error} />}
          {answer.kind === "clarification" && (
            <section className="empty" aria-labelledby="answer-title">
              <h2 id="answer-title" tabIndex={-1}>
                {answer.clarification.question}
              </h2>
              <p className="actions">
                {answer.clarification.options.map((o) => (
                  <button
                    type="button"
                    key={o}
                    onClick={() =>
                      ask(answerClarification(state.question, o, answer.clarification.options))
                    }
                  >
                    {o}
                  </button>
                ))}
              </p>
              <p className="quiet">
                A choice is added to your question and asked again. You can also reword the
                question.
              </p>
            </section>
          )}
          {answer.kind === "plan" && (
            <section
              className={answer.origin.simulated ? "plan is-simulated" : "plan"}
              aria-labelledby="answer-title"
            >
              <h2 id="answer-title" tabIndex={-1}>
                {answer.origin.simulated ? "Simulated plan" : "Plan"} for “{state.question}”
              </h2>
              <PlanView
                answer={answer}
                info={pg.info}
                sortable={
                  resource?.columns.filter((c) => c.capabilities.sort).map((c) => c.name) ?? []
                }
                execution={session.status === "ready" ? session.value.execution : NO_EXECUTION}
                onEdit={pg.edit}
                onRun={pg.run}
              />
            </section>
          )}
        </main>
        {datasource && <SchemaBrowser schema={schema} userName={user.name} />}
      </div>
    </>
  );
}

/**
 * Moves the focus to what a request brought, but only if the user is still
 * where they started it.
 */
function useAnswerFocus(answer: ReturnType<typeof usePlayground>["state"]["answer"]) {
  const kind = answer.kind;
  const run = answer.kind === "plan" ? answer.run.status : undefined;
  const asked = useRef(false);
  useEffect(() => {
    const active = document.activeElement;
    const waiting = active === document.body || document.getElementById("ask")?.contains(active);
    if (asked.current && waiting) document.getElementById("answer-title")?.focus();
    asked.current = kind === "asking";
  }, [kind]);
  useEffect(() => {
    const active = document.activeElement;
    if (active !== document.body && active?.id !== "run") return;
    if (run === "done") document.getElementById("results-title")?.focus();
    if (run === "changed") document.getElementById("review")?.focus();
  }, [run]);
}
