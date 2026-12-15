# QueryBridge

Embeddable developer infrastructure for turning natural language into validated, typed query plans over your own data sources. **Status: phase 01 foundation only** — a Go gateway with health/readiness endpoints, an ESM TypeScript SDK for those endpoints, and a synthetic multi-tenant PostgreSQL + pgvector fixture environment. No natural-language querying exists yet.

## Quick start
```bash
make check        # static analysis, unit tests, builds, vuln scans
make integration  # disposable Docker environment + integration tests
make up           # local DB (127.0.0.1:55432) + gateway (127.0.0.1:8080)
curl -s http://127.0.0.1:8080/readyz
```

See [docs/development.md](docs/development.md) for prerequisites and commands, [docs/product/charter.md](docs/product/charter.md) for scope and non-goals, [docs/adr/](docs/adr/README.md) for decisions and [docs/security/threat-model.md](docs/security/threat-model.md) for the threat model.

## Working on this repository
`AGENTS.md` is the canonical coding-agent contract; `agent.md` is an identical compatibility copy — keep both synchronized. The phase plan lives in the local, Git-ignored `.plan/` directory; keep a separate backup of it. The owner performs all Git operations.
