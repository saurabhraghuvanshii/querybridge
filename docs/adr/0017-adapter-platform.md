# ADR 0017 — Adapter platform: one contract, declared capabilities, a DSL and MongoDB

Status: proposed (phase 09). Extends [ADR 0013](0013-deterministic-postgresql-compiler.md). Guides: [docs/adapters](../adapters/README.md).

## Context
The planner called the PostgreSQL compiler directly. Other systems support less than the IR can say, and similar operators often mean something else: in MongoDB `null < 5` is true. The risk is not an error but a plausible wrong answer. Developers also need to add their own filter language without changing the gateway.

## Decision
**A small, versioned contract (`qb.adapter/v1`).** An adapter has a static manifest and one method, `Compile`. It is a pure function from validated IR to text and parameters. Schema discovery is a separate optional interface. Execution and vocabulary resolution, which the plan lists as optional, are not defined: nothing would implement or use them yet. They can be added as further optional interfaces without breaking adapters.

**Refuse before compiling.** The manifest lists query shapes, logic, relationship steps and, per type, the operators, aggregates and buckets. The registry compares the query with it and reports everything uncovered as `unsupported_by_adapter`. The adapter does not run. An omission in the manifest therefore gives a clear error, not a wrong query.

**Check after compiling.** The registry requires dense parameter positions, a use of each parameter, and a bound tenant. Output columns are computed centrally. This finds bugs; it does not prove a query right.

**Trusted code, compiled in.** Adapters are listed in `internal/adapter/builtin`. There is no plugin loading. Hosting other people's adapters would need process isolation, which is not built.

**Conformance suite.** `conformance.Run` probes every declared and undeclared capability with 68 shared queries and generated ones. The integration tests run the same queries on real systems and compare rows.

**EFL as the custom DSL.** A documented grammar, parser, checker and compiler for a language without literals. Text can never carry a value, so there is nothing to escape. The compiler parses its own output again before returning it.

**MongoDB subset.** The text is a JSON pipeline and values are `let` variables.
- A spike on a real server showed that `let` values are evaluated as expressions: a value `"$t"` returned the field `t`. All values are bound inside `$literal`, by a helper in Go and one in the SDK. A live test uses such values.
- A foreign key in the snapshot does not make a join safe here, since nothing enforces it. Only a unique key does.
- Types without an exact BSON counterpart are refused.

**API.** `Datasource.kind` is now any registered kind; `GET /v1/adapters` lists them. The database constraint checks only the form of the name; the gateway checks that it is registered.

## Evidence
Of the 68 shared queries, MongoDB supports 66 and EFL 43. All of these returned the same rows as PostgreSQL on the fixture data; 41 ran on all three. The EFL side runs in a test interpreter written by the same author, so it checks the compiler and not an independent implementation. MongoDB was tested on 7.0.43 only.

## Consequences
- Supporting a new language is one package and one line in the list. The PostgreSQL output did not change; its golden files are the same.
- The intent prompt does not describe capabilities. A model learns about them from the repair feedback, which costs one more call. If repairs do not help, the answer is 422 `question_unsupported`.
- MongoDB stores no schema that could be checked. Wrong BSON types give wrong results without an error.
- Capabilities are coarse. An adapter refuses special cases itself.
- Migration 0005 is not reversible once datasources of other kinds exist.

## Alternatives considered
| Option | Why not |
|---|---|
| Methods `discoverSchema`, `validate`, `compile`, `execute` and `resolveVocabulary` on every adapter | Most would be empty. Validation is shared, so that adapters cannot weaken it |
| Adapters report unsupported parts themselves | Easy to forget; a forgotten check is a wrong answer |
| Capability levels ("basic", "full") | Real systems do not fit levels |
| Loading adapters as Go plugins, WASM or subprocesses | More attack surface; no user for it yet |
| Values written into MongoDB JSON as typed literals | The text would then contain user data; parameters would be useless for review |
| Emulating missing features in the gateway | Needs query execution, and hides cost |
| Letting `kind` stay an enum in the API | Every custom adapter would need a contract change |
