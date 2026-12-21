"use client";

import type { EffectiveSchema } from "@querybridge/sdk";
import { useCallback, useEffect, useMemo, useReducer, useRef, useState } from "react";
import { api, toErrorBody } from "../lib/client.ts";
import type { ErrorBody, Session } from "../lib/contract.ts";
import { type Draft, fromDraft, missing } from "../lib/draft.ts";
import type { ResourceInfo } from "../lib/filters.ts";
import { INITIAL, type Plan, reduce } from "../lib/state.ts";

/** Typing pauses this long before the gateway is asked to check an edit. */
const CHECK_DELAY_MS = 300;

export type Loaded<T> = { status: "loading" } | { status: "ready"; value: T } | Failed;
type Failed = { status: "failed"; error: ErrorBody };

/** Loads something that depends on `key`, dropping the answer for an earlier key. */
function useLoaded<T>(
  key: string | undefined,
  load: (key: string, signal: AbortSignal) => Promise<T>,
): Loaded<T> {
  const [state, setState] = useState<{ key: string; loaded: Loaded<T> }>();
  const loader = useRef(load);
  loader.current = load;
  useEffect(() => {
    if (key === undefined) return;
    const controller = new AbortController();
    loader.current(key, controller.signal).then(
      (value) => {
        if (!controller.signal.aborted) setState({ key, loaded: { status: "ready", value } });
      },
      (err) => {
        if (!controller.signal.aborted) {
          setState({ key, loaded: { status: "failed", error: toErrorBody(err) } });
        }
      },
    );
    return () => controller.abort();
  }, [key]);
  return state && state.key === key ? state.loaded : { status: "loading" };
}

export function usePlayground(firstUser: string) {
  const [user, setUser] = useState(firstUser);
  const [chosen, setChosen] = useState<string>();
  const [state, dispatch] = useReducer(reduce, INITIAL);

  const session = useLoaded<Session>(user, (u, signal) => api.session(u, signal));
  const datasources = session.status === "ready" ? session.value.datasources : [];
  const datasource = datasources.find((d) => d.id === chosen) ?? datasources[0];
  const datasourceId = datasource?.id;
  const schema = useLoaded<EffectiveSchema>(
    datasourceId && `${user} ${datasourceId}`,
    (_key, signal) => api.schema({ user, datasource_id: datasourceId ?? "" }, signal),
  );

  // One request at a time: a new turn cancels the request of the previous
  // one, and `reduce` drops its answer in case it is already on the way.
  const turn = useRef(0);
  const pending = useRef<AbortController>(undefined);
  const nextTurn = useCallback(() => {
    pending.current?.abort();
    pending.current = new AbortController();
    turn.current += 1;
    return { turn: turn.current, signal: pending.current.signal };
  }, []);
  useEffect(() => () => pending.current?.abort(), []);

  const target = { user, datasource_id: datasourceId ?? "" };
  const loadedSchema = schema.status === "ready" ? schema.value : undefined;

  const ask = async (question: string) => {
    const { turn, signal } = nextTurn();
    dispatch({ type: "ask", turn, question });
    try {
      const response = await api.generate({ ...target, question }, signal);
      const info = resourceInfo(loadedSchema, response.ir?.resource);
      dispatch({ type: "answered", turn, response, info });
    } catch (err) {
      dispatch({ type: "ask_failed", turn, error: toErrorBody(err) });
    }
  };

  const resource = state.answer.kind === "plan" ? state.answer.draft.base.resource : undefined;
  const info = useMemo(() => resourceInfo(loadedSchema, resource), [loadedSchema, resource]);

  const edit = async (draft: Draft) => {
    const { turn, signal } = nextTurn();
    dispatch({ type: "edit", turn, draft, info });
    if (missing(draft, info).length > 0) return;
    await new Promise((resolve) => setTimeout(resolve, CHECK_DELAY_MS));
    if (signal.aborted) return;
    try {
      const response = await api.validate({ ...target, ir: fromDraft(draft, info).ir }, signal);
      dispatch({ type: "checked", turn, response });
    } catch (err) {
      dispatch({ type: "check_failed", turn, error: toErrorBody(err) });
    }
  };

  const run = async (plan: Plan) => {
    const { turn, signal } = nextTurn();
    dispatch({ type: "run", turn });
    try {
      const result = await api.execute({ ...target, ir: plan.ir, plan_id: plan.id }, signal);
      dispatch({ type: "ran", turn, result });
    } catch (err) {
      dispatch({ type: "run_failed", turn, error: toErrorBody(err) });
    }
  };

  const reset = () => dispatch({ type: "reset", turn: nextTurn().turn });

  return {
    user,
    session,
    datasources,
    datasource,
    schema,
    info,
    state,
    ask,
    edit,
    run,
    chooseUser: (id: string) => {
      reset();
      setUser(id);
    },
    chooseDatasource: (id: string) => {
      reset();
      setChosen(id);
    },
  };
}

function resourceInfo(schema: EffectiveSchema | undefined, id: string | undefined): ResourceInfo {
  const resource = schema?.resources.find((r) => r.id === id);
  return { columns: resource?.columns ?? [], enums: schema?.enums ?? [] };
}
