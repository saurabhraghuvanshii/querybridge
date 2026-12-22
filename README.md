# QueryBridge



https://github.com/user-attachments/assets/c753790c-99a5-4fea-bcb9-62ae03544a95



Lets an application answer questions like "orders over 100 from last week" about its own data, without letting a language model write the query. The model fills in a small typed plan; ordinary code checks it against the schema and the user's rights, and compiles it to a parameterized query.

**Status: pre-release.** All planned parts exist and are tested on synthetic data. Nothing is published, there was no outside security review, and a first small run with a real model (40 questions) **did not show better answers than plain text-to-SQL**. [What was measured, and what was not](docs/engineering-report.md).

```
your server ──(question, tenant, user, roles)──▶ gateway
   policy cuts the schema ▶ search finds the relevant part ▶ model fills in a plan
   ▶ validated and authorized ▶ compiled ▶ shown, edited, checked again ▶ run by you, or by the gateway
```

## What it does
- **Typed plans.** The model cannot send SQL. What a plan cannot express is refused. [IR](docs/ir/README.md)
- **Access policies** per role for tables, columns, rows and limits, applied before the model sees the schema and again to every plan. The tenant condition is added by the compiler. [Policies](docs/policy/README.md)
- **Finding the right tables** in large schemas by words, optional vectors, registered aliases and foreign keys. It asks back when a link is ambiguous. [ADR 0016](docs/adr/0016-graph-schema-retrieval.md)
- **PostgreSQL, a MongoDB subset and a custom filter language** from the same plan; write your own adapter in your own repository. [Adapters](docs/adapters/README.md)
- **Execution**, only on PostgreSQL and off by default: read-only, bounded, audited. [Running queries](docs/api/README.md#6-running-queries)
- **Analyses** in several steps within hard limits, off by default. Observed values are kept apart from the model's conclusions. [Analyses](docs/api/README.md#analyses)
- **Ways in:** [HTTP API](docs/api/README.md), [TypeScript SDK](sdk/typescript/README.md), [Go package](examples/embedded/main.go), [MCP server](docs/mcp.md), [playground](docs/playground.md)
- **Operation:** traces and metrics without private data, limits per tenant, circuit breakers. [Observability](docs/operations/observability.md)

## Try it
Needs Docker, Go and Node ([versions](docs/development.md#prerequisites)). Uses synthetic data and a fake engine; nothing leaves your machine except downloads.
```bash
make up            # development key, database, gateway on 127.0.0.1:8080
make playground    # http://127.0.0.1:3000
make down          # stop
```
Watch the [demo video](docs/assets/demo.mp4) (3 minutes), follow the [demo](docs/demo.md), or call the API with the [guide](docs/api/README.md).

## Documentation
| For | Read |
|---|---|
| Integrating | [API guide](docs/api/README.md), [SDK](sdk/typescript/README.md), [policies](docs/policy/README.md), [OpenAPI](api/openapi.yaml), [changelog](docs/api/CHANGELOG.md) |
| Operating | [self-hosting](docs/operations/self-hosting.md), [runbook](docs/operations/runbook.md), [observability](docs/operations/observability.md) |
| Reviewing | [threat model](docs/security/threat-model.md), [engineering report](docs/engineering-report.md), [decisions](docs/adr/README.md), [evaluation](docs/evaluation.md), [benchmarks](docs/benchmarks/README.md), [third-party software](docs/third-party.md) |
| Deciding | [who it is for](docs/product/positioning.md), [other tools](docs/product/comparison.md), [scope](docs/product/charter.md), [roadmap](docs/product/roadmap.md), [compatibility](docs/compatibility.md) |
| Developing | [development guide](docs/development.md), [release checklist](docs/release.md) |

## Licence
[MIT](LICENSE). Software of others: [list](docs/third-party.md).

## Working on this repository
`make check` runs everything that needs no database, `make integration` the rest in disposable containers. `AGENTS.md` is the contract for coding agents; `agent.md` is an identical copy, keep both in sync. The phase plan is in the local, Git-ignored `.plan/` directory; back it up separately. The owner performs all Git operations.
