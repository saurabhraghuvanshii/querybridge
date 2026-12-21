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

// Against the real gateway with QB_ENGINE=fake and the policy of scripts/setup.mjs.

test.beforeEach(async ({ page }) => {
  await page.goto("/");
  await expect(page.getByText("restricted by access policy")).toBeVisible();
});

test("a question becomes a simulated plan that is not run", async ({ page }) => {
  await ask(page, "the most recent orders");
  await expect(page.getByRole("note", { name: "Simulated mode" })).toBeVisible();
  await expect(page.getByRole("heading", { name: "Simulated plan for" })).toBeVisible();
  await expect(query(page)).toContainText('FROM "shop"."orders" AS t0 WHERE t0."tenant_id" = $1');
  await expect(page.getByRole("heading", { name: "Generation only" })).toBeVisible();
  await expect(page.getByRole("button", { name: "Run query" })).toHaveCount(0);
});

test("the gateway compiles every edit again", async ({ page }) => {
  await ask(page, "orders");
  await page.getByRole("button", { name: "Add filter" }).click();
  const first = page.getByRole("group", { name: "Filter 1" }).first();
  await first.getByLabel("Field").selectOption("status");
  await first.getByLabel("Value").selectOption("shipped");
  await expect(query(page)).toContainText('t0."status" = $2::"shop"."order_status"');

  await page.getByRole("button", { name: "Add group" }).click();
  const group = page.getByRole("group", { name: "Group 2" });
  await group.getByLabel("Field").selectOption("total_amount");
  await group.getByLabel("Operator").selectOption("is at least");
  await group.getByLabel("Value").fill("100.50");
  await group.getByRole("button", { name: "Add filter" }).click();
  const second = group.getByRole("group", { name: "Filter 2" });
  await second.getByLabel("Field").selectOption("placed_at");
  await second.getByLabel("Operator").selectOption("is after");
  await second.getByLabel("Value (UTC)").fill("2025-06-01T00:00");
  await expect(query(page)).toContainText('t0."total_amount" >= $3');
  await expect(query(page)).toContainText("OR");
  await expect(query(page)).toContainText('t0."placed_at" > $4');

  await page.getByLabel("Sort by").selectOption("placed_at");
  await page.getByLabel("Direction").selectOption("descending");
  await expect(query(page)).toContainText('ORDER BY t0."placed_at" DESC');
  await page.getByLabel("Rows at most").fill("7");
  const parameters = page.getByRole("table", { name: "Parameters" });
  await expect(parameters).toContainText('"alpha_outfitters"');
  await expect(parameters.getByRole("row").last()).toContainText("7");
  await page.getByText("Plan as IR (JSON)").click();
  await expect(page.getByTestId("ir")).toContainText('"100.50"');
});

test("the gateway's issues appear at their controls", async ({ page }) => {
  await ask(page, "orders");
  await page.getByRole("button", { name: "Add filter" }).click();
  const filter = page.getByRole("group", { name: "Filter 1" });
  await filter.getByLabel("Value").fill("seven");
  await expect(filter.getByLabel("Value")).toHaveAccessibleDescription(/type_mismatch/);
  await expect(query(page)).toHaveCount(0);
  await filter.getByLabel("Operator").selectOption("is one of");
  await filter.getByLabel("Value 1", { exact: true }).fill("1");
  await filter.getByRole("button", { name: "Add value" }).click();
  await filter.getByLabel("Value 2", { exact: true }).fill("x");
  await expect(filter.getByLabel("Value 2", { exact: true })).toHaveAccessibleDescription(
    /type_mismatch/,
  );
  await expect(filter.getByLabel("Value 1", { exact: true })).not.toHaveAttribute(
    "aria-invalid",
    "true",
  );
  await filter.getByRole("button", { name: "Remove value 2" }).click();
  await expect(query(page)).toBeVisible();
  // The policy's limit, not the one of the IR.
  await page.getByLabel("Rows at most").fill("501");
  await expect(page.getByLabel("Rows at most")).toHaveAccessibleDescription(
    /policy_limit_exceeded/,
  );
});

test("each user sees and asks only what the policy grants", async ({ page }) => {
  const schema = page.getByRole("complementary");
  await schema.locator("summary", { hasText: "shop.orders" }).click();
  await expect(schema.getByText("total_amount", { exact: true })).toBeVisible();
  await ask(page, "orders");
  await expect(query(page)).toBeVisible();

  await page.getByLabel("Acting as").selectOption("sam");
  await expect(query(page)).toHaveCount(0);
  await expect(schema.getByRole("heading")).toHaveText("What Sam can query");
  await expect(schema.locator("summary", { hasText: "shop.refunds" })).toHaveCount(0);
  await schema.locator("summary", { hasText: "shop.orders" }).click();
  await expect(schema.getByText("placed_at", { exact: true })).toBeVisible();
  await expect(schema.getByText("total_amount", { exact: true })).toHaveCount(0);
  await ask(page, "orders");
  await expect(page.getByText("rows_restricted")).toBeVisible();

  await page.getByLabel("Acting as").selectOption("bea");
  await expect(schema.locator("summary", { hasText: "shop.refunds" })).toBeVisible();
  await ask(page, "orders");
  await expect(page.getByRole("table", { name: "Parameters" })).toContainText('"beta_books"');

  await page.getByLabel("Acting as").selectOption("gus");
  await expect(schema.getByText("grants this user access")).toBeVisible();
  await ask(page, "orders");
  await expect(query(page)).toHaveCount(0);
});

test("an ambiguous question is clarified", async ({ page }) => {
  await page.getByRole("button", { name: "Total revenue last month" }).click();
  await expect(page.getByRole("heading", { name: /Which currency/ })).toBeFocused();
  await expect(page.getByRole("button", { name: "USD" })).toBeVisible();
  await page.getByRole("button", { name: "EUR" }).click();
  await expect(page.getByLabel("What do you want to know?")).toHaveValue(
    "Total revenue last month (EUR)",
  );
});

test("from question to edited query with the keyboard alone", async ({ page }) => {
  await tabTo(page, "textbox", "What do you want to know?");
  await page.keyboard.type("customers");
  await page.keyboard.press("Enter");
  await expect(page.getByRole("heading", { name: "Simulated plan for" })).toBeFocused();
  await tabTo(page, "button", "Add filter");
  await page.keyboard.press("Space");
  await page.keyboard.type("tier");
  await page.keyboard.press("Tab");
  await page.keyboard.press("Tab");
  await page.keyboard.type("gold");
  await expect(query(page)).toContainText('t0."tier" = $2::"shop"."customer_tier"');
  await expect(page.getByRole("table", { name: "Parameters" })).toContainText('"gold"');
});

test("is accessible and fits in every look", async ({ page }, info) => {
  const check = async () => {
    await expectAccessible(page);
    await expectNoSidewaysScroll(page);
  };
  await inEveryLook(page, info, "start", check);
  await ask(page, "orders");
  await page.getByRole("button", { name: "Add filter" }).click();
  await page.getByRole("group", { name: "Filter 1" }).getByLabel("Field").selectOption("status");
  await expect(query(page)).toContainText("$2");
  await inEveryLook(page, info, "plan", check);
});
