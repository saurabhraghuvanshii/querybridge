# @querybridge/sdk

TypeScript client for the QueryBridge gateway. ESM only, Node 22.12 or newer, no runtime dependencies. **Not published**, and the API it speaks is a draft.

Use it on your server. The API key must never reach a browser.

## Install
```bash
cd sdk/typescript && npm ci && npm run build      # once, in the QueryBridge repository
npm install <path-to-querybridge>/sdk/typescript  # in your project
```

## Use
```ts
import { isApiError, QueryBridgeClient } from "@querybridge/sdk";

const gateway = new QueryBridgeClient({ baseUrl: process.env.QB_URL!, apiKey: process.env.QB_API_KEY! });

// For each request, after your application knows who the user is:
const qb = gateway.forPrincipal({ tenant: user.tenantId, subject: user.id, roles: user.roles });

try {
  const plan = await qb.generate({ datasource_id, question: "orders over 100 last week" });
  if (plan.status === "clarification_needed") {
    // Show plan.clarification and ask again.
  } else {
    // Show the filters of plan.ir. After an edit, validate it again:
    const checked = await qb.validate({ datasource_id, ir: editedIr });
    // Then run checked.query yourself with bound parameters, or let the gateway do it.
  }
} catch (e) {
  if (isApiError(e, "rate_limited")) {
    // Wait e.retryAfterSeconds.
  } else throw e;
}
```

- Failures are typed: `ApiError` with the gateway's `code`, `NetworkError`, `TimeoutError`, `AbortedError`, `InvalidResponseError`. All extend `QueryBridgeError`.
- The client does not retry.
- For MongoDB datasources build the command with `mongoCommand(query)`. Filling in values by hand allows injection.
- Runnable: [`examples/host-integration.mjs`](examples/host-integration.mjs). All endpoints: [API guide](../../docs/api/README.md). What may change: [compatibility](../../docs/compatibility.md#typescript-sdk).
