# ADR 0025 — Evaluation: labeled questions, five architectures, a strict offline gate

Status: proposed (phase 17). Extends [ADR 0014](0014-llm-intent-pipeline.md) and [ADR 0016](0016-graph-schema-retrieval.md). Guide: [docs/evaluation.md](../evaluation.md).

## Context
Claims about QueryBridge rested on small fixtures inside packages. Whether typed IR beats plain text-to-SQL was an assumption. Calling a model costs money and the owner has approved none, so the evaluation must be useful without one and must not blur the difference.

## Decision
**One dataset with two independent labels.** 316 questions, 215 intents, over the shop and 51 more synthetic tables. Each answerable question has gold IR and separately written gold SQL, which must return the same rows on a real database. These checks led to eight corrected labels while the dataset was written.

**Splits by hash of the intent ID.** No list to maintain, no wording on both sides, and adding a question moves nothing.

**Five architectures over the same code.** `typed_ir` is the gateway's engine and planner, not a copy. The SQL ones reuse its search, graph and policy cut. A test keeps the evaluation's selection equal to the engine's.

**Two kinds of evidence, separated by type.** A results file is `model` only when the provider says that it is external and is not the fake one. This is decided in one function, not by a flag. The writer and the report refuse everything else, and empty cells say NOT RUN.

**A gate without tolerance.** Offline metrics are deterministic, so any loss fails; only prompt sizes have 2%. It needs no database and runs in `scripts/check.sh`. The rest is in `scripts/eval.sh`.

**Spending is reserved before each call.** The worst case of a call is written to an append-only journal first and corrected afterwards. A crash can overstate the spending, never understate it. The same file makes a run resumable.

**Model SQL stays out of the gateway.** `cmd/qbeval` is a separate program. It accepts only the fixture on a loopback address and a role that cannot write.

## Measured result
Lexical search, 8 tables, from `eval/results/REPORT.md`. "Complete" means that every table of the gold query is shown.

| Questions | Complete, search only | Complete, with graph | Mean schema bytes |
|---|---|---|---|
| Development, 159 questions, 104 intents | 93.7% | 98.7% | 9,727 → 11,063 |
| Held out, 87 questions, 56 intents | 94.2% | 98.9% | 9,605 → 11,195 |

- Of 46 prepared wrong answers, 34 exist as SQL and as IR. 10 do no harm as SQL and 25 as IR. The mistakes were chosen by hand, so this is no error rate.
- With a model: not run when this was decided. The first small run on 2026-12-22 showed no difference between the architectures ([result](../evaluation.md#first-run-with-a-model)).

The table is unchanged after the fixes of phase 19 ([findings](../evaluation.md#findings)).

## Consequences
- An intended change of retrieval needs `-update` and a reviewed diff, also when it helps most questions and hurts one.
- A new table or question changes the dataset hash, and old results no longer fit the report.
- Same author for schema, questions and labels. The numbers compare versions of this code; they do not predict results on a real schema.

## Alternatives considered
| Option | Why not |
|---|---|
| A public benchmark such as Spider or BIRD | No tenants, roles or policies; licences and downloads; likely in training data. Worth adding for accuracy once live runs are approved |
| Comparing SQL text | Many texts are right; rows decide |
| A model as judge | Costs money and has errors of its own |
| Random splits stored in the file | Easy to change by accident |
| Statistical gate (fail only outside the interval) | Would let real regressions through: with 150 intents the interval is several points wide |
| Scripted answers to fill the comparison table | They would be invented numbers |
