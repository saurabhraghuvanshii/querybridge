# ADR 0004 — Generation-only default and fail-closed posture

Status: proposed (phase 01)

## Context
Model output and retrieved metadata are untrusted. Executing generated queries with datasource credentials is the highest-risk capability QueryBridge could offer.

## Decision
- Default mode is generation-only: return IR + parameterized query; the host executes (or not) under its own authorization. Gateway execution is opt-in, restricted and (from phase 11) bound to principal, schema version, policy version and expiry. Generation-only must work with **no** datasource execution credentials configured.
- Fail closed everywhere, starting in phase 01:
  - Config errors abort startup (typed `FieldError`s, all reported at once, never echoing values).
  - `/readyz` returns 503 when no checks are registered, when the metadata store is not configured, unreachable, missing pgvector, times out or panics.
  - Error details (hosts, users, driver messages) are logged server-side only, never returned in responses.
- Authorization is server-derived and enforced outside the model (phase 02 identity, phase 10 policy engine).

## Consequences
- An unconfigured gateway is live but never ready — orchestrators will not route traffic to it.
- Operators must read logs for failure detail; `X-Request-Id` correlates responses with logs.
