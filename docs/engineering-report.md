# Engineering report

What was built, why it is built this way, what was measured, and what is not known. For the current behaviour read the guides; for each decision the [ADRs](adr/README.md). Written on 2026-12-22, before any release and any outside user.

## The problem
An application wants its users to ask "orders over 100 from last week" instead of filling in a form. A language model can write SQL for that. But then a probabilistic program decides which rows a user gets. It invents columns, joins along the wrong path, forgets the tenant, or follows instructions somebody hid in a table comment. Checking arbitrary SQL afterwards is hard, and nobody can show the user what was understood.

## The idea
The model does not write a query. It fills in a small, typed **plan** ([`qb.ir/v1`](ir/README.md)): resource, conditions, joins along registered relationships, grouping, limit. Ordinary code does everything that has to be right.

```
question ──▶ who is asking?        API key, tenant, roles; set by the host application
         ──▶ what may they see?    schema cut down by the access policy
         ──▶ what is relevant?     word and vector search, then foreign keys
         ──▶ model                 fills in a plan, or asks back
         ──▶ validate, authorize   types, capabilities, policy; errors go back to the model twice at most
         ──▶ compile               PostgreSQL, MongoDB or a filter language; values as parameters
         ──▶ show, edit, run       plan_id binds what was seen to what runs
```

Three consequences follow:
- **What cannot be expressed is refused.** There is no escape to raw SQL. This costs coverage: medians, ratios and comparisons of two columns are missing.
- **The plan can be shown and edited.** Every edit is validated and authorized again.
- **The model cannot widen access.** It never sees tables the user may not read, and the plan is checked again whatever it says. It can still choose a wrong plan over permitted data.

## Decisions that mattered
| Decision | Alternative | Why | Price |
|---|---|---|---|
| Typed plan ([0012](adr/0012-typed-query-ir.md)) | generate SQL and parse it | a closed list is easier to check than an open language | less can be asked, longer prompt |
| Policy cuts the schema first and checks again later ([0018](adr/0018-policy-engine.md)) | only check the answer | names of forbidden columns do not reach the model or the error text | the prompt differs per role |
| Tenant condition added by the compiler to every table read ([0013](adr/0013-deterministic-postgresql-compiler.md)) | tell the model | cannot be forgotten or talked away | tables without a tenant column cannot be queried |
| Search follows foreign keys ([0016](adr/0016-graph-schema-retrieval.md)) | more search results | questions do not name the tables in between | needs declared keys |
| Adapters declare what they can do ([0017](adr/0017-adapter-platform.md)) | approximate | a wrong result without an error is the worst outcome | some valid questions are refused |
| Execution off by default ([0019](adr/0019-query-execution.md)) | always run | most hosts already have a safe way to their data | one more step to set up |
| Exact vector search ([0024](adr/0024-reliability-and-observability.md)) | HNSW index | complete, and fast enough up to 10,000 chunks | about 0.34 s at 50,000 |
| MCP server as a client of the API ([0023](adr/0023-mcp-server.md)) | inside the gateway | no second way around a check | a second program |
| One process, no Redis, no queue ([0001](adr/0001-modular-monolith-go-gateway.md)) | services | no measurement asked for more | limits count per process |

## What was measured
All data is synthetic, on one laptop. The charts are drawn from the committed results by `scripts/charts.mjs`, and `scripts/check.sh` fails if they differ. Methods: [evaluation](evaluation.md), [benchmarks](benchmarks/README.md).

### Answers of a real model
![Right reactions of five architectures on 40 questions with 95% intervals](assets/charts/model-answers.svg)

One run with Claude Opus 5.5 on 40 of the 196 development questions: 201 calls, 3.81 USD. **The gateway was not better than text-to-SQL.** It was right on 35 of 40; the four ways of writing SQL were right on 37 or 38. The intervals overlap widely, so this shows no difference in either direction. It does rule out a claim that typed plans make answers more accurate.

- **Where the gateway missed.** Twice table search did not show the model a table it needed. Three times it answered an ambiguous question instead of asking back; the others also missed some of these. No miss came from the plan format.
- **What it cost.** The gateway's calls cost 1.89 USD of the 3.81, against 0.24 for the shortest SQL prompt. Its prompt is longer and was often written to the cache anew.
- **What it did not test.** Neither SQL nor plans returned forbidden rows, but only 3 questions could show that.

What the plan adds is what the next charts show: rights and tenants that hold even when the model is wrong. Details: [evaluation](evaluation.md#first-run-with-a-model).

### Finding the tables
![Share of held-out questions with all needed tables, search only against search and graph](assets/charts/tables-found.svg)

"Customers who bought sneakers" needs two tables that nobody mentions. The intervals overlap: the set of questions is small, and one author wrote the questions and the search. On the development questions the gain is similar (94% to 99% with 8 tables).

### What it costs in prompt size
![Bytes of the first prompt for five architectures](assets/charts/prompt-size.svg)

The rules of the plan format take most of the room. Against sending a whole schema of 57 tables it is still shorter.

### What happens to mistakes
![34 mistakes as SQL and as typed plan: refused, wrong rows or forbidden rows](assets/charts/wrong-answers.svg)

The SQL ran with a read-only role and without row-level security. **The nine that remain are valid plans with a wrong meaning**, such as counting cancelled orders. No validator finds those; that is why the plan is shown to the user. The mistakes were chosen by hand by the author of the validator, so the shares say nothing about how often a model makes them.

### Under load
![95th percentile latency with and without limits](assets/charts/overload.svg)

Without limits all 256 clients wait; with them, 92–93 questions per second are answered and the rest is refused within a few milliseconds.

![Exact vector search against HNSW by number of chunks](assets/charts/vector-search.svg)

The comparison changed no default, but it uncovered a fault: PostgreSQL parsed the question's vector again for every row. Fixing it made the search 11 times faster at 2,000 and 10,000 chunks.

## What the evaluation found in our own code
Writing 316 labelled questions after the fact found five defects that the unit tests had not, such as an ambiguous "with Ben Okafor" (reviewed or reviewer?) that was never pointed out to the model. They are fixed; what remains of each is in the [findings](evaluation.md#findings). Searching the telemetry for marked text found log lines that contained keys chosen by the author of a query. Running the checks with empty caches and another locale found a generated list that was sorted differently, so the check failed on any other machine.

## Limitations
**Not known**
- Whether typed plans give better or worse answers than text-to-SQL. 40 questions could not tell; the full set of 316 costs about 32–89 USD.
- Whether anyone wants it. There are no users; demand is a [list of hypotheses](product/positioning.md#hypotheses).
- How it does on real schemas, with unclear names and missing foreign keys.
- What an outside security review would find. There was none.

**Not built**
- Medians, ratios, comparisons of two columns, window functions, and any write.
- Execution on anything but PostgreSQL. MongoDB, EFL and Kubernetes are compiled only; the last is a prototype that has met no real cluster.
- User management, an administration page, changing API keys without a restart, budgets in tokens or money, limits shared between gateways.
- Upgrades without a short interruption.

**Known weaknesses**
- A valid plan with the wrong meaning is only noticed by the reader. Warnings cover ambiguous joins and repeated sums.
- The gateway trusts the host application about tenant, subject and roles.
- Without row-level security in your database, only the compiled query separates tenants.
- Text in schemas and rows can influence the model within what the user may read.

The complete list is in the [threat model](security/threat-model.md). What comes next: [roadmap](product/roadmap.md).

## How it was made
In 20 phases with a report each, on a Go gateway, a TypeScript SDK and a Next.js playground. The code, tests, data and documents were written by an AI coding agent under the direction of the owner, who set the scope and rules and approves the phases. The same agent wrote the tests and the evaluation, so they are not an independent check.
