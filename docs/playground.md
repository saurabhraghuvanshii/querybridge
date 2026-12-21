# Playground

A local web page for trying QueryBridge: ask a question, look at the plan the gateway makes, change its filters and see the new query. It uses the SDK like any application would, and works on synthetic data. It is a development tool, **not** something to deploy. Why it is built this way: [ADR 0022](adr/0022-playground.md).

## Start it
```bash
make up            # database and gateway with the fake engine
make playground    # registers the demo shop, builds, serves http://127.0.0.1:3000
```
`make playground-setup` registers the demo shop only. It creates the datasource `playground_shop` for both demo tenants, with its schema and an access policy, and changes nothing when repeated. For work on the playground itself use `npm run dev` in `playground/`.

| Setting (server only) | Default | Meaning |
|---|---|---|
| `QB_GATEWAY_URL` | `http://127.0.0.1:8080` | The gateway |
| `QB_API_KEY` | unset | API key |
| `QB_API_KEY_FILE` | `../.local/dev-api-key` | File with the key, used without `QB_API_KEY` |

The playground needs a key with `datasources:read`, `schema:read` and `query:generate`, plus `query:execute` to run queries. Only the setup needs the write scopes.

**With rows.** Start the gateway with `QB_EXECUTION=enabled make up`. The setup then registers `playground_shop_run`, a datasource for execution, and the page offers "Run query" for it.

## What it does
- **Acting as.** Four demo users with different roles and tenants. The page shows the schema as the chosen user may query it.
- **Simulated or live.** Answers of the fake engine and of the scripted model provider get a yellow, striped mark, a yellow frame and the title "Simulated plan". An answer counts as live only if the gateway says `simulated: false`.
- **Clarifications.** A choice is added to the question in brackets and asked again. The API has no conversation.
- **Filters.** Field, operator, values, nested groups, sort and row limit. Each change is sent to `/v1/queries/validate` after a pause of 0.3 seconds. The page shows only queries that the gateway returned:

| Situation | Compiled query |
|---|---|
| Change is being checked | the previous one, marked as such |
| A field is empty | none |
| Refused by the gateway | none; each issue is shown at the control its `path` points to |
| Accepted | the new one |

- **Read-only conditions.** `exists`, relative times, and fields of related tables are shown in words. They can be removed, but not changed, and are sent exactly as they came. So is every condition you do not touch. Columns, grouping, `having`, offset and time zone cannot be changed.
- **Running.** "Run query" appears only if the gateway has execution enabled, the key may use it, and the current plan is valid. It sends the `plan_id`. If the gateway answers `plan_changed`, nothing was run, and you have to check and review the new query first.

## How it is secured
```
browser ──(user ID, question, IR)──▶ playground server ──(API key, principal)──▶ gateway
```
- The API key stays in the server process. The browser never gets it, or the tenant and subject it acts for.
- The browser sends the ID of a demo user. The server looks up tenant, subject and roles in a fixed list (`src/server/users.ts`). Other arguments are refused.
- The server listens on 127.0.0.1 and answers only if `Host` is a loopback name. This stops DNS rebinding.
- Requests that change or ask something need the page's own `Origin` and JSON. Requests with `Sec-Fetch-Site` from elsewhere are refused.
- The content security policy allows only the page's own files. Nothing is loaded from third parties; the font is part of the build.

There is no login: **everybody who can use this machine's loopback interface can use the key through the playground.** Your application must take the principal from its own session instead of a list.

## Layout
```
playground/src/app/         page and API routes (one line each)
playground/src/server/      configuration, demo users, origin checks, route logic
playground/src/lib/         IR editing, pointer mapping, state; no React, unit tested
playground/src/components/  the page
playground/scripts/         demo data
playground/test/            unit and route tests (node --test)
playground/e2e/             browser tests and the stub gateway
```

## Tests
| Command | What it does |
|---|---|
| `npm test` in `playground/` | editing logic and server routes; part of `make check` |
| `make playground-e2e` | Chromium against a stub gateway (errors, slow answers), against the real gateway in a disposable Compose project, and against a second one that runs queries (edited plan, rows per user, `plan_changed`): keyboard only, axe in light and dark at 1280 and 360 pixels, screenshots in `playground/test-results/screenshots` |

The browser tests need Playwright 1.63's Chromium (`npx playwright install chromium`).

## Limits
- Integers beyond 2^53 lose precision when a browser or the SDK reads JSON. A plan that contains one is shown, but can be neither edited nor run. Typed ones are sent as text, which the gateway refuses. Result cells are not affected; the gateway sends them as strings.
- The operators offered depend on the column type only. A datasource kind that supports fewer gets the issue `unsupported_by_adapter`.
- Timestamps with fractions of a second or another offset than `Z` are edited as text.
- You cannot add a `not`. An existing one is shown, and what is inside it can be edited.
