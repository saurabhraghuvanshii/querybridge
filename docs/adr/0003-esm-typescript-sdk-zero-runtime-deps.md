# ADR 0003 — ESM TypeScript SDK with zero runtime dependencies

Status: proposed (phase 01)

## Context
The SDK runs inside customers' server applications. Every runtime dependency is supply-chain surface for them. Node ≥ 22 provides `fetch`, `AbortSignal.timeout` and `AbortSignal.any`.

## Decision
- `sdk/typescript`, package `@querybridge/sdk`, `"type": "module"`, `exports` map with types, `private: true` (prevents accidental `npm publish`).
- Zero runtime dependencies; dev dependencies pinned exactly (TypeScript 6.0.3, Biome 2.6.8, @types/node 26.6.11) with a committed `package-lock.json`; installs use `npm ci --ignore-scripts`.
- Strict compiler settings (`strict`, `noUncheckedIndexedAccess`, `exactOptionalPropertyTypes`, `verbatimModuleSyntax`).
- Tests use the built-in `node:test` runner on compiled output — no test framework dependency.
- Transport: injectable `fetch`, per-request deadline (default 5 s, max 300 s), caller `AbortSignal`, `redirect: "error"`, response size cap, runtime validation of every response body (gateway output is treated as untrusted input).
- Typed error hierarchy with stable `code` values: `invalid_config`, `network_error`, `timeout`, `aborted`, `http_error`, `invalid_response`.
- Phase 01 surface: `health()` and `ready()` only. Query APIs follow the phase 02 OpenAPI contract.

## Consequences
- No browser credential handling is designed in; the SDK is intended for server-side use (browser use is a phase 14 decision).
- Biome replaces ESLint+Prettier (one pinned binary); it lacks some type-aware ESLint rules — `tsc` strict mode covers the most important ones.

## Alternatives
- axios/ky — rejected (unneeded dependency). Vitest/Jest — rejected for now (node:test is sufficient).
- TypeScript 7.0 (native port) — deferred; 6.0.3 chosen as the conservative, widely supported compiler.
