# ADR 0005 — Pinned toolchain and local CI scripts

Status: proposed (phase 01)

## Context
Reproducible builds and honest verification require exact tool versions and one command that runs every check. The owner performs all Git and remote operations, so CI must run locally without publishing anything.

## Decision
| Tool | Pin | Where |
|---|---|---|
| Go | `go 1.26.0` language, `toolchain go1.26.12` | `go.mod` (GOTOOLCHAIN=auto downloads it) |
| staticcheck | 2026.2.2 (`honnef.co/go/tools v0.8.2`) | `go.mod` `tool` directive |
| govulncheck | `golang.org/x/vuln v1.10.0` | `go.mod` `tool` directive |
| pgx | v5.13.0 | `go.mod` |
| Node | 26.7.0 (min 22) | `.nvmrc`, `engines` |
| TypeScript / Biome / @types/node | 6.0.3 / 2.6.8 / 26.6.11 | `sdk/typescript/package-lock.json` |
| PostgreSQL + pgvector | `pgvector/pgvector:0.8.1-pg18@sha256:508c…8b4c` | `compose.yaml` |
| Go build image | `golang:1.26.12-alpine@sha256:d8fb…85dd` | `Dockerfile` |
| Runtime image | `gcr.io/distroless/static-debian12:nonroot@sha256:afa5…f7ab` | `Dockerfile` |

Versions were chosen at least two weeks after release where possible. **Exception:** Go 1.26.12 (released 2026-12-04) is newer than that, because govulncheck reported 21 reachable standard-library vulnerabilities in the locally installed Go 1.26.4, all fixed by 1.26.12. A first-party security patch outweighs the freshness rule.

Entry points: `scripts/check.sh` (static analysis, unit tests, builds, compose validation, vulnerability scans), `scripts/integration.sh` (disposable Compose environment), wrapped by `make check` / `make integration`. No hosted CI workflow file is added in phase 01 because it could not be executed or verified locally; the scripts are written so a future workflow only needs to call them.

## Consequences
- `go tool` dependencies share the main module graph, so `go.mod` lists `golang.org/x/tools` etc. as indirect requirements. They do not enter the gateway binary. Alternative: a separate `tools/go.mod`; revisit if conflicts appear.
- govulncheck and `npm audit` contact public vulnerability databases with dependency names/versions only; `--skip-vuln` exists for offline runs (reported as skipped, not passed).
