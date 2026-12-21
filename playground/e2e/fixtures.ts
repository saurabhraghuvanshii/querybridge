import { readFileSync } from "node:fs";
import { createRequire } from "node:module";
import { test as base, expect, type Page, type TestInfo } from "@playwright/test";
import type { AxeResults } from "axe-core";

const axeSource = readFileSync(
  createRequire(import.meta.url).resolve("axe-core/axe.min.js"),
  "utf8",
);

/**
 * Every test also checks that the browser gets no part of the API key, talks
 * to nobody but the playground, and logs no error (which includes everything
 * the content security policy blocks).
 */
export const test = base.extend<{ watch: undefined }>({
  watch: [
    async ({ page, baseURL }, use, info) => {
      const secret = String(info.project.metadata.secret);
      const [id = "", token = ""] = secret.slice("qbk_".length).split(".");
      expect(token).toHaveLength(43);
      const problems: string[] = [];
      const bodies: Promise<void>[] = [];
      page.on("console", (m) => {
        // The browser logs every 4xx and 5xx answer; tests cause those on purpose.
        if (m.type() === "error" && !m.text().startsWith("Failed to load resource")) {
          problems.push(`console: ${m.text()}`);
        }
      });
      page.on("pageerror", (e) => problems.push(`page error: ${e.message}`));
      page.on("request", (r) => {
        if (!r.url().startsWith(`${baseURL}/`)) problems.push(`request to ${r.url()}`);
      });
      page.on("response", (r) => {
        bodies.push(
          r.text().then(
            (text) => {
              const all = JSON.stringify(r.headers()) + text;
              if (all.includes(id) || all.includes(token) || all.includes("qbk_")) {
                problems.push(`part of an API key in ${r.url()}`);
              }
            },
            () => {}, // cancelled requests have no body
          ),
        );
      });
      await use(undefined);
      await Promise.all(bodies);
      expect(problems).toEqual([]);
    },
    { auto: true },
  ],
});

export { expect };

export async function ask(page: Page, question: string): Promise<void> {
  await page.getByLabel("What do you want to know?").fill(question);
  await page.getByRole("button", { name: "Ask", exact: true }).click();
}

export function query(page: Page) {
  return page.getByTestId("query");
}

/** Automated accessibility check: WCAG 2.2 A and AA rules plus axe's best practices. */
export async function expectAccessible(page: Page): Promise<void> {
  // The entrance animation of the simulated mark changes what axe can see.
  await page.evaluate(() => Promise.all(document.getAnimations().map((a) => a.finished)));
  await page.evaluate(axeSource);
  const result = await page.evaluate(() =>
    (window as unknown as { axe: { run(): Promise<AxeResults> } }).axe.run(),
  );
  const found = result.violations.map((v) => `${v.id}: ${v.nodes.map((n) => n.target).join(" ")}`);
  expect(found).toEqual([]);
}

export async function expectNoSidewaysScroll(page: Page): Promise<void> {
  const [content, visible] = await page.evaluate(() => [
    document.documentElement.scrollWidth,
    document.documentElement.clientWidth,
  ]);
  expect(content).toBeLessThanOrEqual(visible ?? 0);
}

/** Presses Tab until `name` has the focus, as someone without a pointer would. */
export async function tabTo(page: Page, role: "button" | "combobox" | "textbox", name: string) {
  const target = page.getByRole(role, { name, exact: true }).last();
  for (let i = 0; i < 80; i++) {
    if (await target.evaluate((el) => el === document.activeElement)) return;
    await page.keyboard.press("Tab");
  }
  throw new Error(`Tab never reached ${role} "${name}"`);
}

/** Runs `check` for each look the playground has, and keeps a picture of it. */
export async function inEveryLook(
  page: Page,
  info: TestInfo,
  name: string,
  check: () => Promise<void>,
): Promise<void> {
  for (const colorScheme of ["light", "dark"] as const) {
    for (const [width, height] of [
      [1280, 900],
      [360, 740],
    ] as const) {
      await page.emulateMedia({ colorScheme });
      await page.setViewportSize({ width, height });
      await check();
      const file = `${info.project.name}-${name}-${colorScheme}-${width}.png`;
      await page.screenshot({ path: `test-results/screenshots/${file}`, fullPage: true });
    }
  }
}
