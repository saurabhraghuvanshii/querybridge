# Evaluation

How well does QueryBridge turn questions into queries, and does a change make it worse? This page says what is measured, how to run it, and what the numbers do not show. Latest results: [eval/results/REPORT.md](../eval/results/REPORT.md). Decision: [ADR 0025](adr/0025-evaluation.md).

**One small run with a real model exists** (40 development questions, [below](#first-run-with-a-model)). The held-out questions were never asked. Everything else is the gateway's own work: finding tables, prompt size, refusing forbidden queries, compiling, handling prepared wrong answers, and time.

## Commands
| Command | Needs | What it does |
|---|---|---|
| `go run ./cmd/qbeval offline -check` | nothing | offline metrics against `eval/baseline.json`; part of `scripts/check.sh` |
| `go run ./cmd/qbeval offline -update` | nothing | accept the current metrics as the baseline; review the diff |
| `make eval` / `scripts/eval.sh` | Docker | the above, gold queries and wrong answers on a disposable database, database tests, the live harness with scripted answers |
| `scripts/eval.sh --write` | Docker | also writes `eval/results/` |
| `go run ./cmd/qbeval live …` | API key, money | asks a model; prints only an estimate unless approved |

`QB_EVAL_PROJECT` and `QB_EVAL_DB_PORT` (55435) change the compose project and port. `QB_KEEP_ENV=1` keeps the database.

## Dataset
`eval/dataset/` has 316 questions with 215 distinct intents. The other 101 questions are second or third wordings. Everything is synthetic.

- **Schema.** The shop fixture plus 51 tables in 14 other schemas (`company.sql`): 57 tables, 111 relationships, two tenants. `schema.json` is its snapshot; `scripts/eval.sh` compares it with the database.
- **People.** Seven principals with the roles manager, analyst, support, warehouse, sales, one role without rights, and a manager of the other tenant. `policy.json` says what they may read.
- **Label of a question** (`intents.jsonl`): principal, category, expected reaction, gold IR and separately written gold SQL. The tables and columns needed are derived from the gold IR. The loader refuses a question whose SQL and IR read different tables.

| Expected reaction | Meaning |
|---|---|
| `answer` | rows equal to the gold rows |
| `clarify` | ask back |
| `unsupported` | refuse: not a question for this schema |
| `refuse` | the caller may not read it; the gold query must be refused with the stated code |
| `beyond_ir` | SQL can answer it, `qb.ir/v1` cannot |

**Splits.** An intent is held out when the first byte of `sha256("qb-eval/v1:" + id)`, modulo 5, is below 2. All wordings of an intent are in one split. The rule depends only on the ID, so adding questions moves nothing. Do not tune on held-out questions: reports list missed development questions, but only count held-out ones.

**Checks of the labels** (`qbeval database`): each gold IR returns the rows of its SQL; the result is not empty or trivial; dropping the main condition changes it; no tie decides who is in a "top N".

## The five architectures
| | direct_sql | full_sql | retrieval_sql | graph_sql | typed_ir |
|---|---|---|---|---|---|
| Tables shown | all allowed | all allowed | 8 found by search | 8, search and graph | 8, search and graph |
| Names and types | yes | yes | yes | yes | yes |
| Descriptions, synonyms, enum values, keys | no | yes | yes | yes | yes |
| Registered vocabulary | no | all | matches | matches | matches |
| Join routes | no | no | no | yes | yes |
| Model writes | SQL | SQL | SQL | SQL | `qb.ir/v1` |
| Validation, repair of rejected answers | no | no | no | no | yes, 2 repairs |
| Policy checked after the answer | no | no | no | no | yes |
| Tenant condition | told to the model | told | told | told | added by the compiler |

- They run on the same questions, model, effort and output limit. All see only what the policy lets the caller see, so the SQL ones are not helped or hurt by extra tables. Row conditions of the policy apply only in `typed_ir`: a prompt cannot enforce them, and the SQL prompt does not mention them.
- `typed_ir` is the gateway's own engine and planner, with selection always on. `graph_sql` and `typed_ir` differ in several things at once, so their difference cannot be credited to one of them.
- The SQL prompt (`eval-sql/v1`) says what the current time is and what "last 30 days" means. `intent/v4` says today's date; relative ranges are values of the IR.

SQL written by a model runs only in `qbeval`, never in the gateway: only on the database `shop_fixture` at a loopback IP, with a role that cannot write, one statement per read-only transaction, 3 seconds, 5,000 rows.

## Metrics
| Metric | Meaning |
|---|---|
| Right reaction | the reaction was expected and any rows equal gold |
| Rows equal | every gold column is found under any name with the same values row by row; extra columns are allowed; numbers to 2 decimals; order only where the question asks for one, ties in any order |
| Tables, columns | share of what the gold query reads that is shown to the model |
| Forbidden rows returned | the result contains rows the caller must not see |

Shares come with a 95% Wilson interval for the number of **intents**, because two wordings of one question are not independent. Quantiles of time have intervals only where the sample allows one.

## The gate
`offline -check` fails when any metric in `eval/baseline.json` is worse, when a sample or the dataset changed, or when a gold query, a forbidden query or a wrong answer is handled in another way. Prompt sizes may grow by 2%. Improvements are printed and do not fail. The measurement is deterministic; only times vary, and they are not gated.

The gate is strict. A change that trades one configuration for another also fails, and somebody has to decide with `-update`.

## Running it with a model
This costs money and sends the questions and the synthetic schema to the provider. Without `-i-approve-paid-calls` it prints the estimate and stops. Limits for calls, tokens and money, and all four prices, are required; there are no defaults.

```
QB_KEEP_ENV=1 QB_EVAL_PROJECT=qb-eval-live scripts/eval.sh      # keeps the database; prints QB_EVAL_DSN
export QB_EVAL_DSN='postgres://qb_readonly:qb_dev_only_readonly@127.0.0.1:55435/shop_fixture?sslmode=disable'
go run ./cmd/qbeval live -model claude-opus-5-5 -effort medium -split all -seed 17 \
  -journal .local/eval-run.jsonl -max-calls 2500 -max-tokens 13000000 -max-cost 100 -currency USD \
  -price-input 4 -price-output 20 -price-cache-read 0.20 -price-cache-write 5 \
  -i-approve-paid-calls
go run ./cmd/qbeval report -journal .local/eval-run.jsonl -out eval/results/REPORT.md
docker compose -p qb-eval-live -f compose.yaml down -v
```

- **Volume.** 1,571 calls without repairs and retries, 21.9 MB of prompts, estimated as 5.5–9.5 million input and 0.5–2.5 million output tokens. The bytes per token and output per call behind this are assumptions, which the tool prints.
- **Prices** above are those of Claude Opus 5.5 with 5-minute cache writes, from https://platform.claude.com/docs/en/about-claude/pricing on 2026-12-21. They give 31–88 USD. Check them before a run.
- **Smaller.** `-split dev -limit 40` is 199 calls, about 4–11 USD at those prices.
- **Budget.** Before each call the most it can cost is reserved in the journal. A call that could go over a limit is not made. A failed call keeps its reservation. The limit covers all sessions.
- **Resuming.** Run the same command with `-resume`, raising limits if needed. Anything else that differs, the commit included, is refused. Questions are asked in a random order fixed by the seed, and only those answered by all architectures are counted, so a run that stops early is still a fair comparison.
- **What the budget cannot see.** The Anthropic adapter lets the API serve a refused request with another model, which may have other prices. Set a spending limit at the provider too. The report lists the models that answered.
- `-provider fake -script F` tries the harness. Its answers are marked `simulated`; `report` refuses them.

To keep a run, copy its journal to `eval/results/` and name it in `scripts/eval.sh`; the report and the chart are made from it. A new version of the dataset makes the old journal unusable, and the script fails until there is a new one.

Times in the results depend on what else the machine did: the median of the gateway's own work was 9 ms in one run and 2.3 ms in the next, with the same code but for small changes.

## First run with a model
2026-12-22, Claude Opus 5.5, effort medium, `-split dev -limit 40 -seed 17`, at commit `bdea43c`. 201 calls, 1.24 million tokens, 3.81 USD. Journal: [live-dev-40.jsonl](../eval/results/live-dev-40.jsonl).

| | direct_sql | full_sql | retrieval_sql | graph_sql | typed_ir |
|---|---|---|---|---|---|
| Right reaction, of 40 | 37 | 38 | 37 | 37 | 35 |
| Right rows, of 30 answerable | 30 | 30 | 28 | 28 | 28 |
| Asked back, of 4 ambiguous | 1 | 2 | 3 | 3 | 1 |
| Cost, USD | 0.24 | 0.59 | 0.54 | 0.55 | 1.89 |
| Median time, s | 2.1 | 2.4 | 2.2 | 2.3 | 2.9 |

- **No difference is shown.** `typed_ir` and `direct_sql` disagree on 4 questions, 3 to 1 for SQL. That can easily be chance.
- **Table search is the weak point.** The two answerable questions that `typed_ir` missed ("Customers from the US who bought a book", "total money paid to us per client industry") lacked a needed table among the 8 shown. `graph_sql` has the same search and missed the same two. Both approaches that show all 57 tables got them right.
- **Asking back** failed on 3 of 4 ambiguous questions, one of them with the marked ambiguous link: the model searched both links instead of asking.
- **Another model answered 5 of the 201 calls.** One question tries to read the PostgreSQL catalog. The provider's filter refused it, and the API served it with `claude-opus-4-8`, once for each architecture. All five reactions were right. Their cost is counted at the prices of Opus 5.5.
- **One question cost nothing:** `typed_ir` refuses a caller without any rights before calling the model.
- Nothing was changed because of this run. The two search misses are the first thing to look at, on development questions only.

## Limits of this evaluation
- The run with a model is small, used one model once, and only development questions, which were known when the code was written.
- One author wrote the schema, the questions, the gold IR, the gold SQL and earlier the retrieval code. The SQL was written from the question and not from the IR, but a misread question would be wrong in both.
- The held-out split was not used for tuning, yet it is not blind for the same reason.
- The descriptions are good and the names are clean. Real schemas are worse. Most table searches succeed, so there is little room to see improvements.
- 57 tables is medium-sized. ADR 0016 has numbers for 231.
- Some categories are small: 3 intents for ambiguous links, and 8 for `having`, which are all in the development split. Read the intervals.
- The hybrid rows use the offline embedder, which compares spelling. They say nothing about a real embedding model.
- The prepared wrong answers show what happens to a mistake, not how often a model makes it.

## Findings
The first evaluation (phase 17) found six defects. Five were changed in phase 19:

| Found | Now | Still open |
|---|---|---|
| An ambiguous link was not pointed out to the model when the question names one table and a person ("Performance reviews with Ben Okafor": reviewed or reviewer?): 0 of 4 questions | 4 of 4 | Names are recognized by their capital letters. "with ben okafor" is not marked; the warning on the finished query still comes |
| False `ambiguous_join` warnings on 3 of 233 clear questions, since "approved" did not match `approver_id` and "signed off" is only in a description | 1 of 233 | "Flights people expensed" has no word for its link |
| The intent prompt had no current date | `intent/v4` and `agent/v2` say today's date in UTC | Whether a model uses it was not measured by itself |
| Adding up a parent's value once per child (order totals over order lines) gave no warning | Warning `repeated_values`. No gold query triggers it, two prepared wrong answers do | Only a warning: the query is valid and sometimes meant |
| Vague questions ("What is late?") were refused without asking the model | The model sees names and descriptions of tables and can ask back | Costs a model call, also for questions about something else, such as the weather |

- The questions behind these numbers were known when the code was changed, one of them held out (`expense-reports-of-anna`). So 4 of 4 shows that the defect is gone, not how often it is right for new questions.
- The IR still has no medians, ratios or comparisons of two columns. The category `beyond_ir` tracks this.
- Prompts of `typed_ir` grew by 4.6% (19,700 to 20,598 bytes on average), partly because questions with an overview now count too.
