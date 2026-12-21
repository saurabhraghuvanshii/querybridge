import type { Page } from "@playwright/test";
import { type PolicyDocument, QueryBridgeClient } from "@querybridge/sdk";
import { ask, expect, expectAccessible, query, test } from "./fixtures.ts";

// Against the real gateway with QB_EXECUTION=enabled and the shop fixture.

const run = (page: Page) => page.getByRole("button", { name: "Run query" });

test.beforeEach(async ({ page }) => {
  await page.goto("/");
  await expect(page.getByText("restricted by access policy")).toBeVisible();
});

/** The rows on the page, cells joined with "|". */
async function rows(page: Page): Promise<string[]> {
  const table = page.getByRole("region", { name: "Result rows" });
  await expect(table).toBeVisible();
  return table
    .locator("tbody tr")
    .evaluateAll((all) => all.map((tr) => [...tr.children].map((td) => td.textContent).join("|")));
}

const STATUSES = ["cancelled", "refunded", "pending", "paid", "shipped", "shipped"];

/**
 * Orders as 04_shop_seed.sql makes them: `tenant` is 1 for alpha, 2 for beta.
 * Independent of the gateway on purpose.
 */
function seeded(tenant: number, statuses: string[]) {
  return Array.from({ length: 50 }, (_, i) => i + 1).flatMap((o) => {
    const status = STATUSES[o % 10] ?? "delivered";
    if (!statuses.includes(status)) return [];
    const customer = tenant * 1000 + ((o * 7) % 19) + 1;
    return [{ id: String(tenant * 100_000 + o), customer: String(customer), status }];
  });
}

test("an edited plan is run and shows the rows of the database", async ({ page }) => {
  await ask(page, "orders");
  await page.getByRole("button", { name: "Add filter" }).click();
  const filter = page.getByRole("group", { name: "Filter 1" }).first();
  await filter.getByLabel("Field").selectOption("status");
  await filter.getByLabel("Value").selectOption("shipped");
  await expect(query(page)).toContainText('t0."status" = $2');
  await run(page).click();
  expect(await rows(page)).toEqual(
    seeded(1, ["shipped"]).map((o) => `${o.id}|${o.customer}|shipped|USD`),
  );
  await expect(page.getByText(/^10 rows in \d+ ms\./)).toBeVisible();
  await expect(page.getByText("The rows are real")).toBeVisible();
  await page.getByText("Where this comes from").click();
  await expect(
    page.getByText(/schema [\d.]+ ms, generation .*, policy .*, compilation/),
  ).toBeVisible();
  await expectAccessible(page);
});

test("each user gets the rows the policy grants", async ({ page }) => {
  await page.getByLabel("Acting as").selectOption("sam");
  await expect(page.getByRole("complementary").getByRole("heading")).toHaveText(
    "What Sam can query",
  );
  await ask(page, "orders");
  await run(page).click();
  const open = seeded(1, ["pending", "paid", "shipped"]);
  expect((await rows(page)).map((r) => r.split("|")[0])).toEqual(open.map((o) => o.id));

  await page.getByLabel("Acting as").selectOption("bea");
  await expect(page.getByRole("complementary").getByRole("heading")).toHaveText(
    "What Bea can query",
  );
  await ask(page, "orders");
  await run(page).click();
  const own = await rows(page);
  expect(own).toHaveLength(50);
  expect(own.every((r) => r.startsWith("2000"))).toBe(true);
});

test("nothing runs after the policy changed, until the plan is reviewed", async ({ page }) => {
  const admin = new QueryBridgeClient({
    baseUrl: process.env.QB_PG_RUN_GATEWAY_URL ?? "",
    apiKey: process.env.QB_PG_API_KEY ?? "",
    principal: { tenant: "alpha_outfitters", subject: "admin" },
  });
  const { items } = await admin.listDatasources({ limit: 100 });
  const ds = items.find((d) => d.name === "playground_shop_run")?.id ?? "";
  const { policy, revision } = await admin.getPolicy(ds);
  if (!policy) throw new Error("the demo datasource has no policy");
  const put = (revision: number, policy: PolicyDocument) =>
    admin.putPolicy(ds, { revision, policy });

  await ask(page, "orders");
  await expect(run(page)).toBeVisible();
  // Analysts now see pending orders only.
  const rules = policy.rules.map((r) => {
    const orders = r.resources["shop.orders"];
    if (r.id !== "analysts" || !orders) return r;
    const pending = { op: "eq" as const, field: { column: "status" }, value: "pending" };
    return { ...r, resources: { ...r.resources, "shop.orders": { ...orders, rows: pending } } };
  });
  await put(revision, { ...policy, rules });
  try {
    await run(page).click();
    await expect(page.getByText("Nothing was run.")).toBeVisible();
    await expect(page.getByRole("region", { name: "Result rows" })).toHaveCount(0);
    await page.getByRole("button", { name: "Check and review again" }).click();
    await expect(query(page)).toContainText('"status" = $2');
    await run(page).click();
    expect((await rows(page)).map((r) => r.split("|")[0])).toEqual(
      seeded(1, ["pending"]).map((o) => o.id),
    );
  } finally {
    await put(revision + 1, policy);
  }
});
