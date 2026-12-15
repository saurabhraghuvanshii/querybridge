# ADR 0007 — API keys plus asserted principal headers

Status: proposed (phase 02; owner chose this option on 2026-12-16)

## Context
QueryBridge is called by the integrating application's server, which already authenticates its own end users and owns authorization. The gateway must know (a) which application is calling and (b) which end user and tenant the request is for, and it must never let a request choose a tenant the application is not entitled to.

## Decision
- **Application authentication:** `Authorization: Bearer qbk_<16 hex id>.<43 char base64url secret>`. The 256-bit secret is generated with `crypto/rand` by `querybridge keygen`, shown once and never stored. The key file stores `secret_sha256` only (fast hash is adequate for high-entropy secrets). Comparison uses `crypto/subtle`, and an unknown key id is compared against a dummy hash so timing does not reveal which ids exist.
- **Key binding:** each key record names one `application_id`, an explicit list of `tenants` (no wildcards) and `scopes` (`datasources:read`, `datasources:write`, `query:generate`, `query:execute`). It can be `disabled` or carry an `expires_at`.
- **End-user principal:** `QB-Tenant` (required, must be in the key's tenant list, otherwise 403 `tenant_not_allowed`), `QB-Subject` (required, opaque id) and `QB-Roles` (optional, at most 32, passed through for the phase 10 policy engine). Repeated principal headers are rejected (400), so a proxy and the gateway cannot disagree about which value wins.
- **Bodies never carry identity:** strict decoding rejects unknown fields. Identity-like fields (`tenant_id`, `tenant`, `principal`, `subject`, `roles`, `application_id`, …) return 400 `forbidden_field`.
- **Uniform 401:** missing, malformed, unknown, wrong-secret, disabled and expired keys all return the same 401 body with `WWW-Authenticate`. The precise reason and key id (never the secret) go to the server log.
- **Key storage:** a JSON key file (`QB_API_KEYS_FILE`) is loaded at startup and validated strictly. Unset means an empty key set, so every `/v1` request is rejected (fail closed). Invalid content aborts startup. Changes require a restart.

## Consequences
- The host application is trusted to assert the subject truthfully within its tenants. That matches the architecture: the host's authorization stays authoritative, and QueryBridge limits the blast radius to the tenants bound to the key.
- The key file holds hashes only and is mounted read-only into the container (mode 0644 so the non-root user can read it).
- Rotation means adding a new key, deploying, then disabling the old one. There is no hot reload yet.

## Alternatives
- **Per-request signed principal JWT** (HMAC): adds expiry and replay protection for the principal, but the key holder can mint tokens anyway. It adds a dependency and integration effort. Can be layered on later without breaking the v1 header contract.
- **External IdP JWT via JWKS:** best fit for enterprise SSO, but needs an IdP for local development and key-rotation handling. Deferred.
- **mTLS:** strong application identity, but operationally heavy for a first integration. Deferred.
