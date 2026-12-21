import { defineConfig } from "@playwright/test";

// scripts/playground-e2e.sh sets these up. Without the gateways' URLs only
// the tests against the stub run, which need nothing but `npm run build`.
const port = Number(process.env.QB_PG_E2E_PORT ?? 3914);
const stubUrl = `http://127.0.0.1:${port}`;
const appOnStub = `http://127.0.0.1:${port + 1}`;
const gatewayUrl = process.env.QB_PG_GATEWAY_URL;
const runGatewayUrl = process.env.QB_PG_RUN_GATEWAY_URL;
// "gateway" only generates, "execution" also runs queries.
const real = [
  { name: "gateway", gateway: gatewayUrl },
  { name: "execution", gateway: runGatewayUrl },
].flatMap(({ name, gateway }, i) =>
  gateway ? [{ name, gateway, url: `http://127.0.0.1:${port + 2 + i}` }] : [],
);
const stubKey = `qbk_0123456789abcdef.${"S".repeat(43)}`;

export default defineConfig({
  testDir: "e2e",
  outputDir: "test-results",
  // The stub's settings are shared, so tests run one after the other.
  workers: 1,
  forbidOnly: true,
  retries: 0,
  reporter: "list",
  use: { trace: "retain-on-failure" },
  projects: [
    {
      name: "stub",
      testMatch: "stub.spec.ts",
      use: { baseURL: appOnStub },
      metadata: { secret: stubKey, stubUrl },
    },
    ...real.map(({ name, url }) => ({
      name,
      testMatch: `${name}.spec.ts`,
      use: { baseURL: url },
      metadata: { secret: process.env.QB_PG_API_KEY },
    })),
  ],
  webServer: [
    { command: `node e2e/stub-gateway.mjs ${port}`, url: `${stubUrl}/stub` },
    {
      command: `npm start -- -p ${port + 1}`,
      url: appOnStub,
      env: { QB_GATEWAY_URL: stubUrl, QB_API_KEY: stubKey },
    },
    ...real.map(({ gateway, url }) => ({
      command: `npm start -- -p ${new URL(url).port}`,
      url,
      env: { QB_GATEWAY_URL: gateway, QB_API_KEY: process.env.QB_PG_API_KEY ?? "" },
    })),
  ],
});
