import type { IRPredicate, SchemaEnum } from "@querybridge/sdk";
import {
  arity,
  type Column,
  defaultValue,
  isTextMatch,
  type LeafOp,
  operatorsFor,
  toLiteral,
} from "./operators.ts";

/**
 * The editable form of an IR `where`. Conditions the editor cannot represent
 * become `fixed` nodes that hold the original predicate. A condition the
 * user has not touched keeps its original too (`source`), so opening and
 * sending a plan never changes it.
 */
export type FilterNode = GroupNode | NotNode | LeafNode | FixedNode;

export interface GroupNode {
  id: string;
  kind: "group";
  op: "and" | "or";
  args: FilterNode[];
  /** The editor added this group around a `where` that is a single condition. */
  implicit?: boolean;
}

export interface NotNode {
  id: string;
  kind: "not";
  arg: FilterNode;
}

export interface LeafNode {
  id: string;
  kind: "leaf";
  column: string;
  op: LeafOp;
  /** Values as typed: none, one or several, depending on the operator. */
  values: string[];
  caseSensitive: boolean;
  source?: IRPredicate;
}

export interface FixedNode {
  id: string;
  kind: "fixed";
  predicate: IRPredicate;
}

/** What the editor needs to know about the queried resource. */
export interface ResourceInfo {
  columns: readonly Column[];
  enums: readonly SchemaEnum[];
}

let lastId = 0;

export function newId(): string {
  lastId += 1;
  return `n${lastId}`;
}

export function fromWhere(where: IRPredicate | undefined, info: ResourceInfo): GroupNode {
  const node = where && fromPredicate(where, info);
  if (node?.kind === "group") return node;
  return { id: newId(), kind: "group", op: "and", args: node ? [node] : [], implicit: true };
}

function fromPredicate(p: IRPredicate, info: ResourceInfo): FilterNode {
  const id = newId();
  switch (p.op) {
    case "and":
    case "or":
      return { id, kind: "group", op: p.op, args: p.args.map((a) => fromPredicate(a, info)) };
    case "not":
      return { id, kind: "not", arg: fromPredicate(p.arg, info) };
    case "exists":
      return { id, kind: "fixed", predicate: p };
  }
  const column = p.field && info.columns.find((c) => c.name === p.field?.column);
  const values = "values" in p ? p.values : "value" in p ? [p.value] : [];
  const editable =
    column !== undefined &&
    (p.field?.via ?? []).length === 0 &&
    operatorsFor(column).includes(p.op) &&
    values.every((v) => typeof v !== "object");
  if (!editable) return { id, kind: "fixed", predicate: p };
  return {
    id,
    kind: "leaf",
    column: column.name,
    op: p.op,
    values: values.map(String),
    caseSensitive: "case_sensitive" in p && p.case_sensitive === true,
    source: p,
  };
}

export function newLeaf(info: ResourceInfo): LeafNode | undefined {
  const column = info.columns[0];
  if (column === undefined) return undefined;
  const op = operatorsFor(column)[0] ?? "is_null";
  return {
    id: newId(),
    kind: "leaf",
    column: column.name,
    op,
    values: arity(op) === "none" ? [] : [defaultValue(column, info.enums)],
    caseSensitive: false,
  };
}

/** A new group combines its conditions the other way than the group it is added to. */
export function newGroup(parent: GroupNode, info: ResourceInfo): GroupNode | undefined {
  const leaf = newLeaf(info);
  return (
    leaf && { id: newId(), kind: "group", op: parent.op === "and" ? "or" : "and", args: [leaf] }
  );
}

export type LeafChange = Partial<Pick<LeafNode, "column" | "op" | "values" | "caseSensitive">>;

/** Applies an edit, keeping the operator and values as far as they still make sense. */
export function changeLeaf(leaf: LeafNode, change: LeafChange, info: ResourceInfo): LeafNode {
  const { source: _, ...next } = { ...leaf, ...change };
  const before = info.columns.find((c) => c.name === leaf.column);
  const after = info.columns.find((c) => c.name === next.column);
  if (after === undefined) return next;
  const allowed = operatorsFor(after);
  if (!allowed.includes(next.op)) next.op = allowed[0] ?? "is_null";
  if (before?.category !== after.category || before.enum !== after.enum) next.values = [];
  const wanted = arity(next.op);
  if (wanted === "none") next.values = [];
  else if (next.values.length === 0) next.values = [defaultValue(after, info.enums)];
  else if (wanted === "one") next.values = next.values.slice(0, 1);
  if (!isTextMatch(next.op)) next.caseSensitive = false;
  return next;
}

export function mapNode(
  root: GroupNode,
  id: string,
  change: (node: FilterNode) => FilterNode,
): GroupNode {
  const visit = (node: FilterNode): FilterNode => {
    if (node.id === id) return change(node);
    if (node.kind === "group") return { ...node, args: node.args.map(visit) };
    if (node.kind === "not") return { ...node, arg: visit(node.arg) };
    return node;
  };
  return visit(root) as GroupNode;
}

/** Removes a node, and the groups and negations that are empty without it. */
export function removeNode(root: GroupNode, id: string): GroupNode {
  const prune = (node: FilterNode): FilterNode | undefined => {
    if (node.id === id) return undefined;
    if (node.kind === "group") {
      const args = node.args.flatMap((a) => prune(a) ?? []);
      return args.length > 0 ? { ...node, args } : undefined;
    }
    if (node.kind === "not") {
      const arg = prune(node.arg);
      return arg && { ...node, arg };
    }
    return node;
  };
  return (prune(root) as GroupNode | undefined) ?? { ...root, args: [], implicit: true };
}

export function addNode(root: GroupNode, groupId: string, child: FilterNode): GroupNode {
  return mapNode(root, groupId, (n) =>
    n.kind === "group" ? { ...n, args: [...n.args, child] } : n,
  );
}

/** JSON pointer into the IR to the ID of the control that edits this part. */
export type Pointers = Map<string, string>;

/**
 * Builds the IR `where`, recording in `pointers` which control stands for
 * which part. Pointers follow the document that is sent.
 */
export function toWhere(
  root: GroupNode,
  info: ResourceInfo,
  pointers: Pointers = new Map(),
): IRPredicate | undefined {
  if (root.args.length === 0) return undefined;
  const only = root.args[0];
  if (root.implicit && root.args.length === 1 && only) {
    return toPredicate(only, info, "/where", pointers);
  }
  return toPredicate(root, info, "/where", pointers);
}

function toPredicate(
  node: FilterNode,
  info: ResourceInfo,
  path: string,
  pointers: Pointers,
): IRPredicate {
  pointers.set(path, node.id);
  switch (node.kind) {
    case "group":
      return {
        op: node.op,
        args: node.args.map((a, i) => toPredicate(a, info, `${path}/args/${i}`, pointers)),
      };
    case "not":
      return { op: "not", arg: toPredicate(node.arg, info, `${path}/arg`, pointers) };
    case "fixed":
      return node.predicate;
    case "leaf":
      pointers.set(`${path}/field`, `${node.id}-field`);
      pointers.set(`${path}/op`, `${node.id}-op`);
      pointers.set(`${path}/value`, `${node.id}-value-0`);
      for (const i of node.values.keys()) {
        pointers.set(`${path}/values/${i}`, `${node.id}-value-${i}`);
      }
      return node.source ?? leafPredicate(node, info);
  }
}

function leafPredicate(leaf: LeafNode, info: ResourceInfo): IRPredicate {
  const field = { column: leaf.column };
  const category = info.columns.find((c) => c.name === leaf.column)?.category ?? "other";
  const values = leaf.values.map((v) => toLiteral(category, v));
  const value = values[0] ?? "";
  switch (leaf.op) {
    case "is_null":
    case "is_not_null":
      return { op: leaf.op, field };
    case "in":
    case "not_in":
      return { op: leaf.op, field, values };
    case "contains":
    case "starts_with":
    case "ends_with":
      return {
        op: leaf.op,
        field,
        value: String(value),
        ...(leaf.caseSensitive && { case_sensitive: true }),
      };
    default:
      return { op: leaf.op, field, value };
  }
}

/** IDs of the value controls that are still empty and must not be. */
export function missingValues(root: GroupNode, info: ResourceInfo): string[] {
  const visit = (node: FilterNode): string[] => {
    if (node.kind === "group") return node.args.flatMap(visit);
    if (node.kind === "not") return visit(node.arg);
    if (node.kind === "fixed") return [];
    if (info.columns.find((c) => c.name === node.column)?.category === "text") return [];
    return node.values.flatMap((v, i) => (v === "" ? [`${node.id}-value-${i}`] : []));
  };
  return visit(root);
}
