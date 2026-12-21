# ADR 0022 — Playground: server-side SDK, a fixed list of users, and an editor that only edits what it understands

Status: proposed (phase 14). Guide: [docs/playground.md](../playground.md).

## Context
People should be able to try QueryBridge without writing an integration, and see how a question becomes a plan and a query. The API key acts for whole tenants, so it must not reach a browser (ADR 0007). The IR can express more than a simple form can show. The query a person sees must be the one that would run.

## Decision
**The SDK runs in the Next.js server only.** The browser calls five route handlers of the same origin. They read the key for each request, build the principal and call the SDK.

**The principal is an ID in a fixed list.** The browser sends `alice`, not a tenant. Unknown arguments are errors, so an attempt to add `tenant` is noticed.

**The origin is checked twice.** Next.js' proxy checks the `Host` of every request, and each route handler checks `Host`, `Origin`, `Sec-Fetch-Site` and the content type itself. The handlers do not depend on the framework having run the proxy.

**The editor works on a tree that remembers its origin.** Every condition becomes a node. If the editor cannot represent it, the node holds the original and is read-only. A condition nobody touched is sent as its original object, not rebuilt. So opening a plan never changes it.

**The gateway is the only validator.** Typed text that does not fit its type is sent as it is, and the gateway's issue is shown at the control. The page has no second set of rules that could disagree. Only empty fields are held back.

**Issues are placed by JSON pointer.** Building the IR also records which control each pointer belongs to. An issue goes to the closest one.

**One turn counter.** Each action gets a number and cancels the previous request. The reducer ignores answers with an old number. It is a plain function, so the order of answers is tested without a browser.

**Not live unless it says so.** Only `simulated: false` counts as live.

## Consequences
- The playground is an example of an integration, but its user list must be replaced by a real session.
- New IR features appear read-only at first, and not broken.
- Each edit costs a request.
- The execute answer has a local type until the SDK has one.
- Next.js, React and one font are runtime dependencies of the playground. The SDK still has none.
- `next dev` would write an `AGENTS.md` with its own instructions for coding agents. This is turned off; the repository has its own.

## Alternatives considered
| Option | Why not |
|---|---|
| SDK in the browser with a short-lived token | The gateway has no such tokens, and they would exist only for a demo |
| Free text for tenant and roles | Handy for testing policies, but trains the wrong pattern and lets any page visitor act as anyone |
| Server actions | Next.js checks their origin, but their format is internal. Plain routes are easier to test and to copy |
| Building the IR from form state | Simple, but drops what the form does not know |
| Validating in the browser as well | Faster feedback, but a second implementation of the rules |
| A component library, a query builder, a state library | More code than this page needs |
| Vitest and Testing Library | `node --test` runs the logic; Playwright tests the page in a real browser |
