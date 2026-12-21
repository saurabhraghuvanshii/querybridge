import type { IR, IROrderItem, ValidationIssue } from "@querybridge/sdk";
import {
  fromWhere,
  type GroupNode,
  missingValues,
  newId,
  type Pointers,
  type ResourceInfo,
  toWhere,
} from "./filters.ts";

/** The parts of a plan the user can change; everything else stays as in `base`. */
export interface Draft {
  base: IR;
  filters: GroupNode;
  sort: SortItem[];
  limit: string;
}

export interface SortItem {
  id: string;
  /** `field:<column>` or `ref:<output>`; undefined when `source` is read-only. */
  key: string | undefined;
  descending: boolean;
  /** The original item: sent as it is until edited, and the origin of `nulls`. */
  source?: IROrderItem;
}

export function toDraft(ir: IR, info: ResourceInfo): Draft {
  return {
    base: ir,
    filters: fromWhere(ir.where, info),
    sort: (ir.order_by ?? []).map((source) => ({
      id: newId(),
      key: sortKey(source),
      descending: source.direction === "desc",
      source,
    })),
    limit: String(ir.limit),
  };
}

function sortKey(item: IROrderItem): string | undefined {
  if (item.ref !== undefined) return `ref:${item.ref}`;
  return (item.field.via ?? []).length === 0 ? `field:${item.field.column}` : undefined;
}

/** What the query can be sorted by: columns, or the outputs of an aggregation. */
export function sortOptions(ir: IR, sortable: readonly string[]): string[] {
  if (ir.select) return sortable.map((c) => `field:${c}`);
  return [
    ...(ir.group_by ?? []).map((g) => `ref:${g.as ?? g.field.column}`),
    ...(ir.aggregates ?? []).map((a) => `ref:${a.as}`),
  ];
}

export function changeSort(
  item: SortItem,
  change: Partial<Pick<SortItem, "key" | "descending">>,
): SortItem {
  const next = { ...item, ...change };
  if (next.key === undefined) return item;
  const [kind, name] = splitKey(next.key);
  const nulls = item.source?.nulls;
  next.source = {
    ...(kind === "ref" ? { ref: name } : { field: { column: name } }),
    ...(next.descending && { direction: "desc" }),
    ...(nulls && { nulls }),
  };
  return next;
}

export function newSort(key: string): SortItem {
  return changeSort({ id: newId(), key, descending: false }, {});
}

export function splitKey(key: string): [kind: string, name: string] {
  const at = key.indexOf(":");
  return [key.slice(0, at), key.slice(at + 1)];
}

/** Builds the IR to send, and the controls that its parts belong to. */
export function fromDraft(draft: Draft, info: ResourceInfo): { ir: IR; pointers: Pointers } {
  const pointers: Pointers = new Map([["/limit", "limit"]]);
  const { where: _w, order_by: _o, ...rest } = draft.base;
  const where = toWhere(draft.filters, info, pointers);
  const order_by = draft.sort.flatMap((s) => s.source ?? []);
  draft.sort.forEach((s, i) => {
    pointers.set(`/order_by/${i}`, s.id);
  });
  // A limit that is not a number is sent as typed; the gateway says what is wrong.
  const limit = /^\d+$/.test(draft.limit) ? Number(draft.limit) : draft.limit;
  return {
    ir: {
      ...rest,
      ...(where && { where }),
      ...(order_by.length > 0 && { order_by }),
      limit: limit as number,
    },
    pointers,
  };
}

/** IDs of the controls the user still has to fill in. */
export function missing(draft: Draft, info: ResourceInfo): string[] {
  return [...missingValues(draft.filters, info), ...(draft.limit === "" ? ["limit"] : [])];
}

export interface PlacedIssues {
  /** Control ID to what is wrong there. */
  at: Map<string, ValidationIssue[]>;
  /** Issues about parts without a control. */
  rest: ValidationIssue[];
}

/** Puts each issue at the control for its path, or for the closest part around it. */
export function placeIssues(issues: readonly ValidationIssue[], pointers: Pointers): PlacedIssues {
  const placed: PlacedIssues = { at: new Map(), rest: [] };
  for (const issue of issues) {
    let path = issue.path;
    while (path !== "" && !pointers.has(path)) path = path.slice(0, path.lastIndexOf("/"));
    const control = pointers.get(path);
    if (control === undefined) placed.rest.push(issue);
    else placed.at.set(control, [...(placed.at.get(control) ?? []), issue]);
  }
  return placed;
}

/**
 * Whether a number lost precision when JSON was parsed. Such a plan is no
 * longer the gateway's, so it is shown but can be neither edited nor run.
 */
export function hasInexactNumber(value: unknown): boolean {
  if (typeof value === "number") return Number.isInteger(value) && !Number.isSafeInteger(value);
  return typeof value === "object" && value !== null && Object.values(value).some(hasInexactNumber);
}
