# ADR 0009 — Integration modes, generation-only default and engines

Status: proposed (phase 02)

## Context
The plan calls for an embedded SDK integration and a standalone self-hosted gateway, with generation-only as the default.

## Decision
**Integration modes** (both use the same gateway binary and the same `/v1` contract):

| Mode | Topology | Who holds datasource credentials | Typical use |
|---|---|---|---|
| Embedded SDK (default) | Host backend → SDK → gateway as a sidecar or internal service, loopback or private network | Nobody needs them: generation-only | Add NL filters to an existing admin or console. The host runs the returned parameterized SQL through its own data layer and authorization. |
| Standalone gateway | Several services → a shared self-hosted gateway | Gateway, via `credential_ref` (execution mode, phase 11) | Central analytics or search service with gateway-side execution. |

"Embedded" means the SDK is embedded in the host. The gateway is not linked in-process as a library: one process boundary keeps the key, policy and LLM credentials out of host code. An in-process Go library mode can be reconsidered after phase 12. (Changed in phase 11: Go hosts can embed the gateway, see [ADR 0019](0019-query-execution.md).)

**Datasource modes:**
- `generation_only` (default): `credential_ref` is forbidden, so no credentials are needed.
- `execution`: requires a credential *reference* (`env:NAME`, `file:/path`, `vault:path`), never a secret. A database CHECK constraint backs this up. Registration and `/v1/queries/execute` return 403 `execution_disabled` until phase 11 implements restricted execution. (Since phase 11: unless `QB_EXECUTION=enabled`; references must be in the tenant's namespace.)

**Engines:** `QB_ENGINE`
- `unavailable` — the binary's default. Generate and validate return 503 `engine_unavailable`. The gateway never pretends to work.
- `fake` — deterministic and local. It never calls a model or reads customer data, and never interpolates input into SQL; the tenant is always bound as `$1` from the principal. Every response has `simulated: true` and a `simulated_engine` warning. The gateway logs a startup warning when it is enabled. The local Compose environment uses `fake` so the SDK example works; production deployments must not.

## Consequences
- Integrators can build against the full contract today, and replacing the fake engine with the real pipeline (phases 04–12) doesn't change their code.
- The `simulated` flag is part of the contract, so UIs can label fake output.
