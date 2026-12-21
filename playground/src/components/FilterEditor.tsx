"use client";

import type { ValidationIssue } from "@querybridge/sdk";
import { type ReactNode, useEffect, useRef, useState } from "react";
import { explain } from "../lib/explain.ts";
import {
  addNode,
  changeLeaf,
  type FilterNode,
  type FixedNode,
  type GroupNode,
  type LeafNode,
  mapNode,
  newGroup,
  newLeaf,
  type ResourceInfo,
  removeNode,
} from "../lib/filters.ts";
import {
  arity,
  type Column,
  defaultValue,
  enumLabels,
  isTextMatch,
  type LeafOp,
  operatorLabel,
  operatorsFor,
  valueHint,
} from "../lib/operators.ts";

/** What is wrong at which control, and which controls are still empty. */
export interface Problems {
  at: Map<string, ValidationIssue[]>;
  missing: readonly string[];
}

interface Props {
  root: GroupNode;
  info: ResourceInfo;
  problems: Problems;
  onChange: (root: GroupNode) => void;
}

interface Context extends Props {
  focusNext: (...ids: string[]) => void;
}

export function FilterEditor(props: Props) {
  // The first of these controls that exists gets the focus after the next render.
  const next = useRef<string[]>([]);
  useEffect(() => {
    const target = next.current.map((id) => document.getElementById(id)).find((el) => el);
    next.current = [];
    target?.focus();
  });
  const context = {
    ...props,
    focusNext: (...ids: string[]) => {
      next.current = ids;
    },
  };
  return <Group node={props.root} context={context} label="Filters" />;
}

interface GroupProps {
  node: GroupNode;
  context: Context;
  label: string;
  /** Further buttons for the group. */
  children?: ReactNode;
}

function Group({ node, context, label, children }: GroupProps) {
  const { root, info, onChange, focusNext } = context;
  const add = (child: FilterNode | undefined) => {
    if (child === undefined) return;
    const first = child.kind === "group" ? child.args[0] : child;
    focusNext(`${first?.id}-field`);
    onChange(addNode(root, node.id, child));
  };
  return (
    // biome-ignore lint/a11y/useSemanticElements: a fieldset cannot be laid out as this list needs
    <div className="group" role="group" aria-label={label}>
      {node.args.length > 1 && (
        <p className="group-op">
          <label htmlFor={`${node.id}-op`}>Rows must match</label>{" "}
          <select
            id={`${node.id}-op`}
            value={node.op}
            onChange={(e) => {
              const op = e.target.value === "or" ? "or" : "and";
              onChange(mapNode(root, node.id, (n) => (n.kind === "group" ? { ...n, op } : n)));
            }}
          >
            <option value="and">all of these</option>
            <option value="or">any of these</option>
          </select>
        </p>
      )}
      {node.args.length === 0 && (
        <p className="quiet">No filters. The query reads every row this user may see.</p>
      )}
      {node.args.length > 0 && (
        <ul className="conditions">
          {node.args.map((child, i) => (
            <li key={child.id}>
              <Node node={child} parent={node} context={context} position={i + 1} />
            </li>
          ))}
        </ul>
      )}
      <Issues id={node.id} context={context} />
      <p className="actions">
        <button
          type="button"
          id={`${node.id}-add`}
          onClick={() => add(newLeaf(info))}
          disabled={info.columns.length === 0}
        >
          Add filter
        </button>
        <button
          type="button"
          onClick={() => add(newGroup(node, info))}
          disabled={info.columns.length === 0}
        >
          Add group
        </button>
        {children}
      </p>
    </div>
  );
}

interface NodeProps<T extends FilterNode> {
  node: T;
  parent: GroupNode;
  context: Context;
  position: number;
}

function Node({ node, ...rest }: NodeProps<FilterNode>) {
  switch (node.kind) {
    case "group":
      return (
        <div className="nested">
          <Group node={node} context={rest.context} label={`Group ${rest.position}`}>
            <Remove id={node.id} what={`group ${rest.position}`} {...rest}>
              Remove group
            </Remove>
          </Group>
        </div>
      );
    case "not":
      return (
        // biome-ignore lint/a11y/useSemanticElements: see Group
        <div className="nested" role="group" aria-label={`Negation ${rest.position}`}>
          <p className="group-op">Rows must not match</p>
          <Node node={node.arg} {...rest} position={1} />
          <Issues id={node.id} context={rest.context} />
        </div>
      );
    case "fixed":
      return <Fixed node={node} {...rest} />;
    case "leaf":
      return <Leaf node={node} {...rest} />;
  }
}

/** A condition the editor cannot represent: shown, removable, otherwise sent unchanged. */
function Fixed({ node, ...rest }: NodeProps<FixedNode>) {
  return (
    // biome-ignore lint/a11y/useSemanticElements: see Group
    <div className="condition fixed" role="group" aria-label={`Read-only filter ${rest.position}`}>
      <p>
        <code>{explain(node.predicate)}</code>
        <span className="quiet">Read-only. It is sent to the gateway unchanged.</span>
      </p>
      <Remove id={node.id} what={`read-only filter ${rest.position}`} {...rest} />
      <Issues id={node.id} context={rest.context} />
    </div>
  );
}

function Leaf({ node, ...rest }: NodeProps<LeafNode>) {
  const { root, info, onChange, problems, focusNext } = rest.context;
  const column = info.columns.find((c) => c.name === node.column);
  if (column === undefined) return null;
  const change = (c: Parameters<typeof changeLeaf>[1]) =>
    onChange(mapNode(root, node.id, () => changeLeaf(node, c, info)));
  const setValue = (index: number, value: string) =>
    change({ values: node.values.map((v, i) => (i === index ? value : v)) });
  const invalid = (part: string) => problemProps(`${node.id}-${part}`, problems);
  const many = arity(node.op) === "many";
  return (
    // biome-ignore lint/a11y/useSemanticElements: see Group
    <div className="condition" role="group" aria-label={`Filter ${rest.position}`}>
      <div className="condition-parts">
        <div className="part">
          <select
            aria-label="Field"
            value={node.column}
            onChange={(e) => change({ column: e.target.value })}
            {...invalid("field")}
          >
            {info.columns.map((c) => (
              <option key={c.name}>{c.name}</option>
            ))}
          </select>
          <Issues id={`${node.id}-field`} context={rest.context} />
        </div>
        <div className="part">
          <select
            aria-label="Operator"
            value={node.op}
            onChange={(e) => change({ op: e.target.value as LeafOp })}
            {...invalid("op")}
          >
            {operatorsFor(column).map((op) => (
              <option key={op} value={op}>
                {operatorLabel(op, column.category)}
              </option>
            ))}
          </select>
          <Issues id={`${node.id}-op`} context={rest.context} />
        </div>
        {node.values.map((value, i) => (
          // biome-ignore lint/suspicious/noArrayIndexKey: values have no identity of their own
          <div className="part value" key={i}>
            <Value
              column={column}
              labels={enumLabels(column, info.enums)}
              label={many ? `Value ${i + 1}` : "Value"}
              value={value}
              onChange={(v) => setValue(i, v)}
              problem={invalid(`value-${i}`)}
            />
            {many && node.values.length > 1 && (
              <button
                type="button"
                className="plain"
                aria-label={`Remove value ${i + 1}`}
                onClick={() => {
                  focusNext(`${node.id}-more`);
                  change({ values: node.values.filter((_, at) => at !== i) });
                }}
              >
                Remove
              </button>
            )}
            <Issues id={`${node.id}-value-${i}`} context={rest.context} />
          </div>
        ))}
        {many && (
          <button
            type="button"
            id={`${node.id}-more`}
            onClick={() => {
              focusNext(`${node.id}-value-${node.values.length}`);
              change({ values: [...node.values, defaultValue(column, info.enums)] });
            }}
          >
            Add value
          </button>
        )}
        {isTextMatch(node.op) && (
          <label className="check">
            <input
              type="checkbox"
              checked={node.caseSensitive}
              onChange={(e) => change({ caseSensitive: e.target.checked })}
            />
            Match case
          </label>
        )}
      </div>
      <Remove id={node.id} what={`filter ${rest.position}`} {...rest} />
      <Issues id={node.id} context={rest.context} />
    </div>
  );
}

interface RemoveProps {
  id: string;
  what: string;
  parent: GroupNode;
  context: Context;
  children?: string;
}

function Remove(props: RemoveProps) {
  const { root, onChange, focusNext } = props.context;
  return (
    <button
      type="button"
      className="plain remove"
      aria-label={`Remove ${props.what}`}
      onClick={() => {
        focusNext(`${props.parent.id}-add`, `${root.id}-add`);
        onChange(removeNode(root, props.id));
      }}
    >
      {props.children ?? "Remove"}
    </button>
  );
}

interface ValueProps {
  column: Column;
  labels: string[];
  label: string;
  value: string;
  onChange: (value: string) => void;
  problem: ReturnType<typeof problemProps>;
}

/** Forms of a timestamp that the browser's date and time picker keeps exactly. */
const PICKABLE = /^(\d{4}-\d\d-\d\dT\d\d:\d\d(:\d\d)?)?$/;

function Value({ column, labels, label, value, onChange, problem }: ValueProps) {
  const utc = column.category === "timestamptz";
  const local = utc ? value.replace(/Z$/, "") : value;
  // Decided once, so that the control does not change while the user types.
  const [pick] = useState(PICKABLE.test(local) && (value === "" || !utc || value.endsWith("Z")));
  const common = { "aria-label": label, ...problem };
  const options =
    column.category === "enum" ? labels : column.category === "boolean" ? ["true", "false"] : [];
  if (options.length > 0) {
    return (
      <select {...common} value={value} onChange={(e) => onChange(e.target.value)}>
        {!options.includes(value) && <option>{value}</option>}
        {options.map((o) => (
          <option key={o}>{o}</option>
        ))}
      </select>
    );
  }
  if (column.category === "date") {
    return (
      <input {...common} type="date" value={value} onChange={(e) => onChange(e.target.value)} />
    );
  }
  if (pick && (utc || column.category === "timestamp")) {
    return (
      <>
        <input
          {...common}
          aria-label={utc ? `${label} (UTC)` : label}
          type="datetime-local"
          step="1"
          value={local}
          onChange={(e) => {
            const v = e.target.value;
            // The picker leaves out seconds that are zero.
            const full = v.length === 16 ? `${v}:00` : v;
            onChange(full !== "" && utc ? `${full}Z` : full);
          }}
        />
        {utc && <span className="quiet">UTC</span>}
      </>
    );
  }
  const hint = valueHint(column.category, value);
  const numeric = column.category === "integer" ? "numeric" : "decimal";
  return (
    <>
      <input
        {...common}
        type="text"
        autoComplete="off"
        spellCheck={false}
        inputMode={["integer", "decimal", "float"].includes(column.category) ? numeric : "text"}
        value={value}
        onChange={(e) => onChange(e.target.value)}
      />
      {hint && <span className="quiet">{hint}</span>}
    </>
  );
}

/** Connects a control to what `Issues` shows for it. */
export function problemProps(id: string, problems: Problems) {
  const wrong = problems.at.has(id);
  const shown = wrong || problems.missing.includes(id);
  return {
    id,
    ...(wrong && { "aria-invalid": true as const }),
    ...(shown && { "aria-describedby": `${id}-issues` }),
  };
}

export function Issues({ id, context }: { id: string; context: { problems: Problems } }) {
  const { at, missing } = context.problems;
  const issues = at.get(id) ?? [];
  if (missing.includes(id)) {
    return (
      <p className="missing" id={`${id}-issues`}>
        Enter a value.
      </p>
    );
  }
  if (issues.length === 0) return null;
  return (
    <ul className="issues" id={`${id}-issues`}>
      {issues.map((i) => (
        <li key={i.code + i.message}>
          {i.message} <code>{i.code}</code>
        </li>
      ))}
    </ul>
  );
}
