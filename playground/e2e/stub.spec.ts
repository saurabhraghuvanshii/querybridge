import type { Page } from "@playwright/test";
import {
  ask,
  expect,
  expectAccessible,
  expectNoSidewaysScroll,
  inEveryLook,
  query,
  tabTo,
  test,
} from "./fixtures.ts";

const STUB = String(process.env.QB_PG_E2E_PORT ?? 3914);

async function configure(settings: object) {
  await fetch(`http://127.0.0.1:${STUB}/stub`, { method: "PUT", body: JSON.stringify(settings) });
}
async function received(path: string) {
  const res = await fetch(`http://127.0.0.1:${STUB}/stub`);
  const all = (await res.json()) as { received: { path: string; body: { ir: unknown } }[] };
  return all.received.filter((r) => r.path === path).map((r) => r.body);
}

const limit = (page: Page) => page.getByLabel("Rows at most");
const run = (page: Page) => page.getByRole("button", { name: "Run query" });
const status = (page: Page) => page.getByRole("status");

test.beforeEach(async ({ page }) => {
  await configure({});
  await page.goto("/");
  await expect(page.getByText("Schema version 3")).toBeVisible();
});

test.describe("running a query", () => {
  test("shows the rows and sends the plan that was shown", async ({ page }) => {
    await ask(page, "orders");
    await run(page).click();
    const table = page.getByRole("region", { name: "Result rows" });
    await expect(table.getByRole("row").nth(1)).toHaveText("9007199254740993120.50");
    await expect(table.getByRole("row").nth(2)).toHaveText("2null");
    await expect(page.getByText("2 rows in 12 ms.")).toBeVisible();
    await expect(status(page)).toHaveText("Results are ready: 2 rows.");
    const [sent] = await received("/v1/queries/execute");
    expect(sent).toMatchObject({ plan_id: "plan-1-50", ir: { limit: 50 } });
  });

  test("a changed plan has to be reviewed before it can run", async ({ page }) => {
    await configure({ execute: "changed" });
    await ask(page, "orders");
    await run(page).click();
    await expect(page.getByText("Nothing was run.")).toBeVisible();
    await expect(run(page)).toHaveCount(0);
    const review = page.getByRole("button", { name: "Check and review again" });
    await expect(review).toBeFocused();
    await review.click();
    await run(page).click();
    await expect(page.getByRole("region", { name: "Result rows" })).toBeVisible();
    expect(await received("/v1/queries/execute")).toMatchObject([
      { plan_id: "plan-1-50" },
      { plan_id: "plan-2-50" },
    ]);
  });

  test("results disappear with an edit, also ones still on the way", async ({ page }) => {
    await configure({ execute: "slow" });
    await ask(page, "orders");
    await run(page).click();
    await expect(page.getByRole("button", { name: "Running…" })).toBeVisible();
    await limit(page).fill("20");
    await page.waitForTimeout(1800);
    await expect(page.getByRole("region", { name: "Result rows" })).toHaveCount(0);
    await expect(query(page)).toBeVisible();
    await expect(run(page)).toBeVisible();
  });

  test("failures, cut off and empty results are told apart", async ({ page }) => {
    await configure({ execute: "failed" });
    await ask(page, "orders");
    await run(page).click();
    await expect(page.getByRole("alert").filter({ hasText: "took too long" })).toBeVisible();
    await configure({ execute: "truncated" });
    await run(page).click();
    await expect(page.getByText("The result was cut off.")).toBeVisible();
    await configure({ execute: "empty" });
    await run(page).click();
    await expect(page.getByText("No row matches these filters.")).toBeVisible();
  });

  test("is not offered by a gateway that only generates", async ({ page }) => {
    await configure({ execution_enabled: false });
    await page.reload();
    await ask(page, "orders");
    await expect(page.getByRole("heading", { name: "Generation only" })).toBeVisible();
    await expect(page.getByText("It does not run them.")).toBeVisible();
    await expect(run(page)).toHaveCount(0);
  });
});

test.describe("simulated and live", () => {
  test("a simulated answer is marked everywhere it matters", async ({ page }) => {
    // The mode of the model engine is known only from an answer.
    await expect(page.getByRole("note", { name: "Mode not known yet" })).toBeVisible();
    await configure({ simulated: true });
    await ask(page, "orders");
    await expect(page.getByRole("note", { name: "Simulated mode" })).toBeVisible();
    await expect(page.getByRole("note", { name: "Live mode" })).toHaveCount(0);
    await expect(page.getByRole("heading", { name: "Simulated plan for" })).toBeVisible();
    await run(page).click();
    await expect(page.getByText("the query comes from a simulated answer")).toBeVisible();
    // An edited simulated plan is still a simulated plan.
    await limit(page).fill("20");
    await expect(run(page)).toBeVisible();
    await expect(page.getByRole("note", { name: "Simulated mode" })).toBeVisible();
  });

  test("a live answer names its model", async ({ page }) => {
    await ask(page, "orders");
    await expect(page.getByRole("note", { name: "Live mode" })).toContainText("stub-model-1");
    await expect(page.getByText("Simulated")).toHaveCount(0);
    await page.getByText("Where this comes from").click();
    await expect(page.getByText("intent/v3")).toBeVisible();
    await expect(page.getByText("plan-1-50")).toBeVisible();
  });
});

test.describe("races", () => {
  test("a slow answer to an earlier edit does not replace a newer one", async ({ page }) => {
    await ask(page, "orders");
    await limit(page).fill("111");
    await expect.poll(() => received("/v1/queries/validate")).toHaveLength(1);
    await expect(page.getByText("Checking your change.").last()).toBeVisible();
    await expect(run(page)).toHaveCount(0);
    await limit(page).fill("25");
    await expect(status(page)).toHaveText("Query is up to date.");
    await page.waitForTimeout(1800);
    const parameters = page.getByRole("table", { name: "Parameters" });
    await expect(parameters.getByRole("row").nth(2)).toContainText("25");
    await run(page).click();
    await expect(page.getByText("2 rows in")).toBeVisible();
    expect(await received("/v1/queries/execute")).toMatchObject([{ plan_id: "plan-1-25" }]);
  });

  test("neither does the answer to an earlier question or for another user", async ({ page }) => {
    await ask(page, "slow nested orders");
    await expect.poll(() => received("/v1/queries/generate")).toHaveLength(1);
    await ask(page, "orders");
    await expect(page.getByRole("heading", { name: "Plan for “orders”" })).toBeVisible();
    await page.waitForTimeout(1800);
    await expect(page.getByRole("heading", { name: "Plan for “orders”" })).toBeVisible();

    await ask(page, "slow orders");
    await page.getByLabel("Acting as").selectOption("bea");
    await page.waitForTimeout(1800);
    await expect(query(page)).toHaveCount(0);
  });

  test("typing asks the gateway once", async ({ page }) => {
    await ask(page, "orders");
    await limit(page).fill("");
    await expect(page.getByText("Fill in the empty fields to get a query.")).toBeVisible();
    await expect(query(page)).toHaveCount(0);
    await limit(page).pressSequentially("123", { delay: 40 });
    await expect(status(page)).toHaveText("Query is up to date.");
    expect(await received("/v1/queries/validate")).toMatchObject([{ ir: { limit: 123 } }]);
  });
});

test.describe("editing", () => {
  test("changes only what was edited", async ({ page }) => {
    await ask(page, "nested orders");
    const filters = page.getByRole("group", { name: "Filters" });
    await expect(filters.getByRole("group", { name: /^Read-only filter/ })).toHaveCount(3);
    await filters
      .getByRole("group", { name: "Filter 1" })
      .first()
      .getByLabel("Value")
      .selectOption("shipped");
    await expect.poll(() => received("/v1/queries/validate")).toHaveLength(1);
    const [first] = await received("/v1/queries/validate");
    const rel = "shop.orders.orders_customer_fkey";
    expect(first?.ir).toEqual({
      version: "qb.ir/v1",
      resource: "shop.orders",
      select: [{ field: { column: "id" } }, { field: { column: "total" } }],
      where: {
        op: "and",
        args: [
          { op: "eq", field: { column: "status" }, value: "shipped" },
          {
            op: "or",
            args: [
              { op: "gte", field: { column: "total" }, value: "99.990" },
              { op: "contains", field: { column: "note" }, value: "gift", case_sensitive: false },
            ],
          },
          {
            op: "gte",
            field: { column: "placed_at" },
            value: { relative: { unit: "day", amount: -30 } },
          },
          { op: "eq", field: { via: [{ relationship: rel }], column: "tier" }, value: "gold" },
          { op: "not", arg: { op: "exists", path: [{ relationship: rel, direction: "reverse" }] } },
        ],
      },
      order_by: [{ field: { column: "placed_at" }, direction: "desc", nulls: "last" }],
      limit: 50,
    });
  });

  test("shows a problem at the control that causes it", async ({ page }) => {
    await ask(page, "nested orders");
    const group = page.getByRole("group", { name: "Group 2" });
    const text = group.getByRole("group", { name: "Filter 2" }).getByLabel("Value");
    await text.fill("bad");
    await expect(text).toHaveAccessibleDescription(/that value is refused/);
    await expect(text).toHaveAttribute("aria-invalid", "true");
    await expect(page.locator("[aria-invalid=true]")).toHaveCount(1);
    await expect(query(page)).toHaveCount(0);
    await expect(run(page)).toHaveCount(0);
    await expect(status(page)).toHaveText("The gateway refused the plan: 1 problem.");
    await text.fill("good");
    await expect(query(page)).toBeVisible();
    await expect(page.locator("[aria-invalid=true]")).toHaveCount(0);
  });

  test("shows problems without a control above the query", async ({ page }) => {
    await ask(page, "orders");
    await limit(page).fill("400");
    await expect(page.getByText("too many resources")).toBeVisible();
    await limit(page).fill("ten");
    await expect(limit(page)).toHaveAccessibleDescription(/must be an integer/);
  });

  test("offers controls that fit the type", async ({ page }) => {
    await ask(page, "orders");
    await page.getByRole("button", { name: "Add filter" }).click();
    const filter = page.getByRole("group", { name: "Filter 1" });
    const [field, op] = [filter.getByLabel("Field"), filter.getByLabel("Operator")];
    await expect(field).toBeFocused();
    await expect(filter.getByText("Enter a value.")).toBeVisible();

    const last = async () => {
      await expect(status(page)).toHaveText("Query is up to date.");
      const ir = (await received("/v1/queries/validate")).at(-1)?.ir;
      return (ir as { where?: unknown } | undefined)?.where;
    };
    await field.selectOption("gift");
    await filter.getByLabel("Value").selectOption("false");
    expect(await last()).toEqual({ op: "eq", field: { column: "gift" }, value: false });

    await field.selectOption("placed_at");
    await op.selectOption("is before");
    await filter.getByLabel("Value (UTC)").fill("2026-01-31T09:30");
    expect(await last()).toEqual({
      op: "lt",
      field: { column: "placed_at" },
      value: "2026-01-31T09:30:00Z",
    });

    await field.selectOption("due_on");
    await filter.getByLabel("Value").fill("2026-02-01");
    expect(await last()).toEqual({ op: "lt", field: { column: "due_on" }, value: "2026-02-01" });

    await field.selectOption("status");
    await op.selectOption("is one of");
    await filter.getByRole("button", { name: "Add value" }).click();
    await filter.getByLabel("Value 2", { exact: true }).selectOption("paid");
    expect(await last()).toEqual({
      op: "in",
      field: { column: "status" },
      values: ["pending", "paid"],
    });

    await field.selectOption("extra");
    await expect(op.getByRole("option")).toHaveText(["is null", "is not null"]);
    expect(await last()).toEqual({ op: "is_null", field: { column: "extra" } });
  });

  test("a plan with a number the browser cannot hold is not touched", async ({ page }) => {
    await ask(page, "huge");
    await expect(page.getByText("cannot hold exactly")).toBeVisible();
    await expect(page.getByRole("button", { name: "Add filter" })).toHaveCount(0);
    await expect(run(page)).toHaveCount(0);
  });
});

test("a clarification is answered by choosing", async ({ page }) => {
  await ask(page, "revenue");
  await expect(page.getByRole("heading", { name: "Which currency?" })).toBeFocused();
  await page.getByRole("button", { name: "USD" }).click();
  await expect(page.getByLabel("What do you want to know?")).toHaveValue("revenue (USD)");
  await page.getByRole("button", { name: "EUR" }).click();
  await expect(page.getByRole("heading", { name: "Plan for “revenue (EUR)”" })).toBeVisible();
});

test("errors say what happened and what to do", async ({ page }) => {
  await ask(page, "broken");
  const alert = page.getByRole("alert").filter({ hasText: "no usable answer" });
  await expect(alert).toContainText("generation_failed");
  await expect(alert).toContainText("req-stub");
  await ask(page, "orders");
  await limit(page).fill("503");
  await expect(page.getByText("try again later")).toBeVisible();
  await expect(query(page)).toHaveCount(0);
  await page.getByRole("button", { name: "Check again" }).click();
  await expect.poll(() => received("/v1/queries/validate")).toHaveLength(2);
});

test("text from the schema is text", async ({ page }) => {
  await page.getByText("shop.orders").click();
  await expect(page.getByText("<img src=x onerror=alert(1)>")).toBeVisible();
});

test("the server refuses other sites and names", async ({ request, baseURL }) => {
  const data = { user: "alice", datasource_id: "ds_stub", question: "q" };
  const post = (headers: Record<string, string>) =>
    request.post("/api/generate", { data, headers }).then((r) => r.status());
  expect(await post({ Origin: baseURL ?? "" })).toBe(200);
  expect(await post({})).toBe(403);
  expect(await post({ Origin: "http://evil.example" })).toBe(403);
  const rebound = { Host: "evil.example", Origin: "http://evil.example" };
  expect(await post(rebound)).toBe(403);
  expect((await request.get("/", { headers: rebound })).status()).toBe(403);
  const page = await request.get("/");
  expect(page.headers()["content-security-policy"]).toContain("default-src 'none'");
  expect(page.headers()["content-security-policy"]).not.toContain("unsafe");
});

test("everything works with the keyboard alone", async ({ page }) => {
  await page.keyboard.press("Tab");
  await expect(page.getByLabel("Acting as")).toBeFocused();
  await tabTo(page, "textbox", "What do you want to know?");
  await page.keyboard.type("orders");
  await page.keyboard.press("Enter");
  await expect(page.getByRole("heading", { name: "Plan for “orders”" })).toBeFocused();

  await tabTo(page, "button", "Add filter");
  await page.keyboard.press("Enter");
  const filter = page.getByRole("group", { name: "Filter 1" });
  await expect(filter.getByLabel("Field")).toBeFocused();
  await page.keyboard.type("note");
  await expect(filter.getByLabel("Field")).toHaveValue("note");
  await tabTo(page, "textbox", "Value");
  await page.keyboard.type("bad");
  await expect(status(page)).toHaveText("The gateway refused the plan: 1 problem.");
  await expect(filter.getByLabel("Value")).toBeFocused();
  await page.keyboard.press("ControlOrMeta+A");
  await page.keyboard.type("gift");
  await expect(status(page)).toHaveText("Query is up to date.");

  await tabTo(page, "button", "Run query");
  await page.keyboard.press("Enter");
  await expect(page.getByRole("heading", { name: "Results" })).toBeFocused();

  await page.keyboard.press("Shift+Tab");
  for (let i = 0; i < 40; i++) {
    if (await page.getByLabel("Remove filter 1").evaluate((el) => el === document.activeElement))
      break;
    await page.keyboard.press("Shift+Tab");
  }
  await page.keyboard.press("Enter");
  await expect(page.getByRole("button", { name: "Add filter" })).toBeFocused();
  await expect(filter).toHaveCount(0);
});

test("is accessible and fits in every look", async ({ page }, info) => {
  const check = async () => {
    await expectAccessible(page);
    await expectNoSidewaysScroll(page);
  };
  await page.getByText("shop.orders").click();
  await inEveryLook(page, info, "start", check);
  await ask(page, "nested orders");
  await expect(query(page)).toBeVisible();
  await run(page).click();
  await expect(page.getByRole("region", { name: "Result rows" })).toBeVisible();
  await inEveryLook(page, info, "results", check);
  await page.getByRole("group", { name: "Group 2" }).getByLabel("Value").last().fill("bad");
  await expect(page.getByText("that value is refused")).toBeVisible();
  await inEveryLook(page, info, "invalid", check);
  await configure({ simulated: true, execute: "changed" });
  await ask(page, "orders");
  await run(page).click();
  await expect(page.getByText("Nothing was run.")).toBeVisible();
  await inEveryLook(page, info, "changed", check);
});

test("does not move when the user prefers less motion", async ({ page }) => {
  await page.emulateMedia({ reducedMotion: "reduce" });
  await configure({ simulated: true });
  await ask(page, "orders");
  const note = page.getByRole("note", { name: "Simulated mode" });
  await expect(note).toHaveCSS("animation-name", "none");
});
