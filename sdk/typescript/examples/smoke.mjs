// Smoke test / usage example: checks a running gateway with the built SDK.
//   npm run build && QB_GATEWAY_URL=http://127.0.0.1:8080 node examples/smoke.mjs
// Exits 0 only when the gateway is live AND ready.
import { QueryBridgeClient, QueryBridgeError } from "../dist/src/index.js";

const baseUrl = process.env.QB_GATEWAY_URL ?? "http://127.0.0.1:8080";
const client = new QueryBridgeClient({ baseUrl, timeoutMs: 3000 });

try {
  const live = await client.health();
  const ready = await client.ready();
  console.log(JSON.stringify({ live, ready }));
  process.exitCode = ready.ready ? 0 : 2;
} catch (err) {
  if (err instanceof QueryBridgeError) {
    console.error(`smoke failed: ${err.code}: ${err.message}`);
  } else {
    console.error("smoke failed:", err);
  }
  process.exitCode = 1;
}
