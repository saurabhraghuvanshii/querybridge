# ADR 0023 — MCP server as a client of the API; Kubernetes prototype

Status: proposed (phase 15). Extends [ADR 0007](0007-api-key-and-principal-headers.md), [ADR 0017](0017-adapter-platform.md) and [ADR 0021](0021-bounded-analysis.md). Guide: [docs/mcp.md](../mcp.md).

## Context
MCP clients should be able to use a gateway. Their model is outside of our control, may run at another company, and reads whatever a tool returns. The plan also asks for a prototype beyond databases, without a production cluster.

## Decision
**A separate program that calls `/v1`.** `cmd/querybridge-mcp` adds no way around a check, because it has none to add. Tenant isolation, policy, plan binding, limits and audit stay in one place.

**One principal per process, from the environment.** MCP over stdio has no login. Tool arguments are written by a model, so an identity in them would be a wish of the model.

**stdio only.** A network transport would need OAuth and a mapping of its users to tenants. That is a product decision, not a flag.

**Rows are off by default.** This is the rule of `QB_AGENT_SEND_ROWS` for another model. The compiled query is off too: its parameters show the tenant and the policy's conditions.

**`execute_query` needs the `plan_id`.** The API accepts execution without one for hosts that know what they do. A model must show a plan first, and what runs is what was shown.

**Tools depend on scopes and settings.** The server asks `whoami` once and offers only what can work. The gateway still checks each call.

**Official Go SDK (`modelcontextprotocol/go-sdk`), pinned.** It brings six indirect modules. Protocol versions, cancellation and schema checks are not worth writing again. Numbers pass through unchanged, which a test verifies for 64-bit values.

**Kubernetes as the prototype adapter, in `examples/`.** It uses only the public packages. Of the candidates it tests the contract hardest: very few operators, two selector languages, and missing labels that match `!=`. Tenant means namespace. The mapping of columns to labels and fields is given to its constructor and refuses Secrets. The gateway compiles; the host sends the request.

## Consequences
- A second binary to build, and to ship in the image.
- Scopes that change need a restart of the process.
- What a column can do still depends on its mapping: a manifest describes types, not columns. So `in` on `phase` is refused while compiling, and a model learns it only from the error.
- The gateway cannot run these queries. Execution stays PostgreSQL only.
- The stand-in was written from the public documentation. The adapter has not met a real API server.

## Alternatives considered
| Option | Why not |
|---|---|
| MCP endpoint inside the gateway | A second authentication model on the same port, for clients that hosts do not control |
| Tenant as a tool argument, checked against the key | Lets the model pick any tenant of the key |
| One tool that answers a question with rows | Nobody sees the plan before it runs |
| PromQL | Needs an extension of the IR first ([extension paths](../adapters/extension-paths.md#promql)) |
| GraphQL | No standard for filters, and nested results that the contract cannot describe |
| Writing the protocol ourselves | More code to keep correct than the dependency costs |
