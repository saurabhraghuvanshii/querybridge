import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";
import { describe, test } from "node:test";
import type { EffectiveSchema, IR, IRPredicate } from "@querybridge/sdk";
import {
  changeSort,
  fromDraft,
  hasInexactNumber,
  missing,
  newSort,
  placeIssues,
  sortOptions,
  toDraft,
} from "../src/lib/draft.ts";
import {
  addNode,
  changeLeaf,
  type FilterNode,
  fromWhere,
  type LeafNode,
  mapNode,
  newGroup,
  newLeaf,
  type ResourceInfo,
  removeNode,
  toWhere,
} from "../src/lib/filters.ts";
import { operatorsFor, toLiteral } from "../src/lib/operators.ts";

const root = new URL("../../", import.meta.url);
const schema = JSON.parse(
  readFileSync(new URL("test/integration/testdata/shop_schema.golden.json", root), "utf8"),
) as Pick<EffectiveSchema, "resources" | "enums">;

function infoFor(id: string): ResourceInfo {
  const resource = schema.resources.find((r) => `${r.schema}.${r.name}` === id);
  assert.ok(resource, id);
  return { columns: resource.columns, enums: schema.enums };
}

const orders = infoFor("shop.orders");
const status = (value: string): IRPredicate => ({ op: "eq", field: { column: "status" }, value });

function plan(where?: IRPredicate): IR {
  return {
    version: "qb.ir/v1",
    resource: "shop.orders",
    select: [{ field: { column: "id" } }],
    ...(where && { where }),
    limit: 10,
  };
}

function leaves(node: FilterNode): LeafNode[] {
  if (node.kind === "group") return node.args.flatMap(leaves);
  if (node.kind === "not") return leaves(node.arg);
  return node.kind === "leaf" ? [node] : [];
}

function only(node: FilterNode): LeafNode {
  const [leaf, ...others] = leaves(node);
  assert.ok(leaf);
  assert.equal(others.length, 0);
  return leaf;
}

describe("round trip", () => {
  for (const dir of ["valid", "canonical"]) {
    const folder = new URL(`internal/ir/testdata/${dir}/`, root);
    for (const name of readdirSync(folder)) {
      const ir = JSON.parse(readFileSync(new URL(name, folder), "utf8")) as IR;
      if (!schema.resources.some((r) => `${r.schema}.${r.name}` === ir.resource)) continue;
      test(`${dir}/${name} is sent as it came`, () => {
        const info = infoFor(ir.resource);
        assert.deepEqual(fromDraft(toDraft(ir, info), info).ir, ir);
      });
    }
  }

  test("a group of one condition stays a group", () => {
    const where: IRPredicate = { op: "or", args: [status("paid")] };
    assert.deepEqual(toWhere(fromWhere(where, orders), orders), where);
  });

  test("explicit defaults and spellings are kept", () => {
    const where: IRPredicate = {
      op: "and",
      args: [
        { op: "gte", field: { column: "total_amount", via: [] }, value: 10 },
        { op: "contains", field: { column: "currency" }, value: "", case_sensitive: false },
      ],
    };
    assert.deepEqual(toWhere(fromWhere(where, orders), orders), where);
  });
});

describe("parts the editor cannot represent", () => {
  const fixed: IRPredicate[] = [
    {
      op: "gte",
      field: { column: "placed_at" },
      value: { relative: { unit: "day", amount: -30 } },
    },
    { op: "eq", field: { column: "tier", via: [{ relationship: "r" }] }, value: "gold" },
    // The same name exists on the queried resource, but this is another column.
    { op: "eq", field: { column: "id", via: [{ relationship: "r" }] }, value: 1 },
    { op: "exists", path: [{ relationship: "r", direction: "reverse" }], where: status("x") },
    { op: "eq", field: { column: "not_in_the_schema" }, value: 1 },
    { op: "gt", field: { column: "status" }, value: "paid" },
  ];

  test("become read-only and survive edits around them", () => {
    const where: IRPredicate = { op: "and", args: [status("paid"), { op: "or", args: fixed }] };
    const tree = fromWhere(where, orders);
    const leaf = only(tree);
    const edited = mapNode(tree, leaf.id, () => changeLeaf(leaf, { values: ["shipped"] }, orders));
    assert.deepEqual(toWhere(edited, orders), {
      op: "and",
      args: [status("shipped"), { op: "or", args: fixed }],
    });
  });

  test("an array or JSON column only has null checks", () => {
    assert.deepEqual(operatorsFor({ name: "a", category: "text", array: true }), [
      "is_null",
      "is_not_null",
    ]);
    assert.deepEqual(operatorsFor({ name: "a", category: "json", array: false }), [
      "is_null",
      "is_not_null",
    ]);
  });

  test("a number that lost precision is found anywhere in a plan", () => {
    const where = JSON.parse('{"op":"in","field":{"column":"id"},"values":[1,9007199254740993]}');
    assert.equal(hasInexactNumber(plan(where)), true);
    assert.equal(hasInexactNumber(plan(status("9007199254740993"))), false);
    assert.equal(hasInexactNumber({ a: [1.5e300, null, 2 ** 53 - 1] }), true);
    assert.equal(hasInexactNumber({ a: [1.5, null, 2 ** 53 - 1] }), false);
  });
});

describe("editing", () => {
  test("a changed field takes the operators and values of its type", () => {
    const leaf = only(fromWhere(status("paid"), orders));
    const amount = changeLeaf(leaf, { column: "total_amount" }, orders);
    assert.deepEqual([amount.op, amount.values], ["eq", [""]]);
    const back = changeLeaf({ ...amount, op: "gte" }, { column: "status" }, orders);
    assert.deepEqual([back.op, back.values], ["eq", ["pending"]]);
  });

  test("a changed operator keeps the values it can use", () => {
    const leaf = only(fromWhere(status("paid"), orders));
    const many = changeLeaf(leaf, { op: "in" }, orders);
    assert.deepEqual(many.values, ["paid"]);
    const two = changeLeaf(many, { values: ["paid", "shipped"] }, orders);
    assert.deepEqual(changeLeaf(two, { op: "ne" }, orders).values, ["paid"]);
    const none = changeLeaf(two, { op: "is_null" }, orders);
    assert.deepEqual(toWhere(fromWhere(undefined, orders), orders), undefined);
    assert.deepEqual(none.values, []);
    assert.deepEqual(changeLeaf(none, { op: "eq" }, orders).values, ["pending"]);
  });

  test("literals have the JSON type of their column", () => {
    assert.equal(toLiteral("integer", "42"), 42);
    assert.equal(toLiteral("integer", "4.2"), "4.2");
    assert.equal(toLiteral("integer", "9007199254740993"), "9007199254740993");
    assert.equal(toLiteral("decimal", "10.50"), "10.50");
    assert.equal(toLiteral("float", "1e3"), 1000);
    assert.equal(toLiteral("float", "x"), "x");
    assert.equal(toLiteral("boolean", "false"), false);
    assert.equal(toLiteral("text", "42"), "42");
  });

  test("match case is sent only when it is on and applies", () => {
    const leaf = only(
      fromWhere({ op: "contains", field: { column: "currency" }, value: "u" }, orders),
    );
    const sensitive = changeLeaf(leaf, { caseSensitive: true }, orders);
    const tree = { ...fromWhere(undefined, orders), args: [sensitive] };
    assert.deepEqual(toWhere(tree, orders), {
      op: "contains",
      field: { column: "currency" },
      value: "u",
      case_sensitive: true,
    });
    assert.equal(changeLeaf(sensitive, { op: "eq" }, orders).caseSensitive, false);
  });

  test("a single condition becomes a group when another is added, and back", () => {
    const tree = fromWhere(status("paid"), orders);
    const leaf = newLeaf(orders);
    assert.ok(leaf);
    const two = addNode(tree, tree.id, { ...leaf, values: ["7"] });
    const id: IRPredicate = { op: "eq", field: { column: "id" }, value: 7 };
    assert.deepEqual(toWhere(two, orders), { op: "and", args: [status("paid"), id] });
    assert.deepEqual(toWhere(removeNode(two, leaf.id), orders), status("paid"));
  });

  test("removing the last condition removes the groups around it", () => {
    const where: IRPredicate = {
      op: "or",
      args: [{ op: "not", arg: { op: "and", args: [status("paid")] } }],
    };
    const tree = fromWhere(where, orders);
    const empty = removeNode(tree, only(tree).id);
    assert.equal(toWhere(empty, orders), undefined);
    assert.equal(
      "where" in fromDraft({ ...toDraft(plan(where), orders), filters: empty }, orders).ir,
      false,
    );
    const leaf = newLeaf(orders);
    assert.ok(leaf);
    const again = addNode(empty, empty.id, { ...leaf, values: ["1"] });
    assert.equal(toWhere(again, orders)?.op, "eq");
  });

  test("a new group combines the other way and starts with one condition", () => {
    const tree = fromWhere(undefined, orders);
    const group = newGroup(tree, orders);
    assert.equal(group?.op, "or");
    assert.equal(group?.args.length, 1);
    assert.equal(newGroup(tree, { columns: [], enums: [] }), undefined);
  });

  test("empty values are missing, except for text", () => {
    const draft = toDraft(plan(), orders);
    const leaf = newLeaf(orders);
    assert.ok(leaf);
    const filters = addNode(draft.filters, draft.filters.id, leaf);
    assert.deepEqual(missing({ ...draft, filters, limit: "" }, orders), [
      `${leaf.id}-value-0`,
      "limit",
    ]);
    const text = changeLeaf(leaf, { column: "currency" }, orders);
    assert.deepEqual(missing({ ...draft, filters: { ...filters, args: [text] } }, orders), []);
  });
});

describe("sort and limit", () => {
  test("an edit keeps where nulls go", () => {
    const ir: IR = {
      ...plan(),
      order_by: [{ field: { column: "id" }, direction: "desc", nulls: "first" }],
    };
    const draft = toDraft(ir, orders);
    const [item] = draft.sort;
    assert.ok(item);
    const sort = [changeSort(item, { key: "field:placed_at", descending: false })];
    assert.deepEqual(fromDraft({ ...draft, sort }, orders).ir.order_by, [
      { field: { column: "placed_at" }, nulls: "first" },
    ]);
    assert.equal("order_by" in fromDraft({ ...draft, sort: [] }, orders).ir, false);
  });

  test("sorting through a relationship is read-only", () => {
    const item = { field: { column: "tier", via: [{ relationship: "r" }] } };
    const draft = toDraft({ ...plan(), order_by: [item] }, orders);
    const [sort] = draft.sort;
    assert.ok(sort);
    assert.equal(sort.key, undefined);
    assert.equal(changeSort(sort, { descending: true }), sort);
    assert.deepEqual(fromDraft(draft, orders).ir.order_by, [item]);
  });

  test("an aggregation is sorted by its outputs", () => {
    const ir: IR = {
      version: "qb.ir/v1",
      resource: "shop.orders",
      group_by: [{ field: { column: "currency" } }, { field: { column: "status" }, as: "state" }],
      aggregates: [{ fn: "count", as: "n" }],
      limit: 5,
    };
    assert.deepEqual(sortOptions(ir, ["id"]), ["ref:currency", "ref:state", "ref:n"]);
    assert.deepEqual(newSort("ref:n").source, { ref: "n" });
    assert.deepEqual(sortOptions(plan(), ["id"]), ["field:id"]);
  });

  test("a limit that is no number is sent as typed", () => {
    const draft = toDraft(plan(), orders);
    assert.equal(fromDraft({ ...draft, limit: "25" }, orders).ir.limit, 25);
    assert.equal(fromDraft({ ...draft, limit: "ten" }, orders).ir.limit as unknown, "ten");
  });
});

describe("issues", () => {
  const issue = (path: string) => ({ path, code: "invalid_value", message: path });
  const where: IRPredicate = {
    op: "and",
    args: [
      status("paid"),
      { op: "not", arg: { op: "in", field: { column: "id" }, values: [1, 2] } },
      { op: "exists", path: [{ relationship: "r" }], where: status("x") },
    ],
  };
  const ir: IR = { ...plan(where), order_by: [{ field: { column: "id" } }] };
  const draft = toDraft(ir, orders);
  const { pointers } = fromDraft(draft, orders);
  const [first, second] = leaves(draft.filters);
  assert.ok(first && second);
  const third = draft.filters.args[2]?.id;

  const cases: [path: string, control: string | undefined][] = [
    ["/where/args/0/field/column", `${first.id}-field`],
    ["/where/args/0/op", `${first.id}-op`],
    ["/where/args/0/value", `${first.id}-value-0`],
    ["/where/args/1/arg/values/1", `${second.id}-value-1`],
    ["/where/args/1/arg/values", second.id],
    ["/where/args/2/where/value", third],
    ["/where/args", draft.filters.id],
    ["/order_by/0/field/column", draft.sort[0]?.id],
    ["/limit", "limit"],
    ["/limits", undefined],
    ["/select/0/field", undefined],
    ["", undefined],
  ];
  for (const [path, control] of cases) {
    test(`${path || "(document)"} is shown at ${control ? "its control" : "the top"}`, () => {
      const placed = placeIssues([issue(path)], pointers);
      assert.deepEqual([...placed.at.keys()], control === undefined ? [] : [control]);
      assert.equal(placed.rest.length, control === undefined ? 1 : 0);
    });
  }

  test("a single condition has pointers without a group", () => {
    const single = toDraft(plan(status("nope")), orders);
    const placed = placeIssues([issue("/where/value")], fromDraft(single, orders).pointers);
    assert.deepEqual([...placed.at.keys()], [`${only(single.filters).id}-value-0`]);
  });

  test("several issues at one control are all kept", () => {
    const placed = placeIssues([issue("/limit"), { ...issue("/limit"), code: "x" }], pointers);
    assert.equal(placed.at.get("limit")?.length, 2);
  });
});
