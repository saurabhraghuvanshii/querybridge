"use client";

import { useEffect, useRef } from "react";
import {
  changeSort,
  type Draft,
  newSort,
  type SortItem,
  sortOptions,
  splitKey,
} from "../lib/draft.ts";
import { explainField } from "../lib/explain.ts";
import { Issues, type Problems, problemProps } from "./FilterEditor.tsx";

interface Props {
  draft: Draft;
  /** Columns that can be sorted by. */
  sortable: readonly string[];
  problems: Problems;
  onChange: (draft: Draft) => void;
}

export function OrderEditor({ draft, sortable, problems, onChange }: Props) {
  const next = useRef<string>(undefined);
  useEffect(() => {
    if (next.current) document.getElementById(next.current)?.focus();
    next.current = undefined;
  });
  const options = sortOptions(draft.base, sortable);
  const unused = options.find((o) => !draft.sort.some((s) => s.key === o));
  const setSort = (sort: SortItem[]) => onChange({ ...draft, sort });
  const change = (id: string, c: Parameters<typeof changeSort>[1]) =>
    setSort(draft.sort.map((s) => (s.id === id ? changeSort(s, c) : s)));
  return (
    <>
      <h3>Sort</h3>
      {draft.sort.length === 0 && <p className="quiet">Not sorted. The order can change.</p>}
      {draft.sort.length > 0 && (
        <ol className="conditions">
          {draft.sort.map((s, i) => (
            <li key={s.id}>
              {/* biome-ignore lint/a11y/useSemanticElements: see FilterEditor */}
              <div className="condition" role="group" aria-label={`Sort ${i + 1}`}>
                <div className="condition-parts">
                  {s.key === undefined ? (
                    <code id={s.id}>
                      {s.source?.field && explainField(s.source.field)}
                      {s.descending ? " descending" : " ascending"} (read-only)
                    </code>
                  ) : (
                    <>
                      <select
                        aria-label="Sort by"
                        value={s.key}
                        onChange={(e) => change(s.id, { key: e.target.value })}
                        {...problemProps(s.id, problems)}
                      >
                        {[...new Set([s.key, ...options])].map((o) => (
                          <option key={o} value={o}>
                            {splitKey(o)[1]}
                          </option>
                        ))}
                      </select>
                      <select
                        aria-label="Direction"
                        value={s.descending ? "desc" : "asc"}
                        onChange={(e) => change(s.id, { descending: e.target.value === "desc" })}
                      >
                        <option value="asc">ascending</option>
                        <option value="desc">descending</option>
                      </select>
                    </>
                  )}
                </div>
                <button
                  type="button"
                  className="plain remove"
                  aria-label={`Remove sort ${i + 1}`}
                  onClick={() => {
                    next.current = "add-sort";
                    setSort(draft.sort.filter((o) => o.id !== s.id));
                  }}
                >
                  Remove
                </button>
                <Issues id={s.id} context={{ problems }} />
              </div>
            </li>
          ))}
        </ol>
      )}
      <p className="actions">
        <button
          type="button"
          id="add-sort"
          onClick={() => {
            const key = unused ?? options[0];
            if (key === undefined) return;
            const item = newSort(key);
            next.current = item.id;
            setSort([...draft.sort, item]);
          }}
          disabled={options.length === 0}
        >
          Add sort
        </button>
      </p>
      <div className="limit">
        <label htmlFor="limit">Rows at most</label>
        <input
          type="text"
          inputMode="numeric"
          autoComplete="off"
          value={draft.limit}
          onChange={(e) => onChange({ ...draft, limit: e.target.value.trim() })}
          {...problemProps("limit", problems)}
        />
        <Issues id="limit" context={{ problems }} />
      </div>
    </>
  );
}
