# ADR 0021 — A bounded agent for questions that take several queries

Status: proposed (phase 13). Guide: [docs/api, "Analyses"](../api/README.md#analyses).

## Context
Query mode turns one question into one query. "How did revenue change, and why?" takes several, and the second depends on the first. For that a model has to choose what to do next, which query mode deliberately does not allow. A model that chooses can be misled by a question, a table comment or a row, can run on without end, and can state numbers that nobody measured.

## Decision
**A separate mode.** `POST /v1/analyses`, scope `analysis:run`, off unless `QB_AGENT=enabled`. Query mode does not import the package and behaves the same with the agent on.

**Tools, not access.** The model calls one of eight tools with typed arguments: `discover`, `retrieve`, `resolve`, `paths`, `generate`, `validate`, `explain`, `execute`. There is no tool for SQL, shell, network or files. Unknown tools and arguments are refused, so an identity cannot be passed. `execute` takes the ID of a plan that the gateway accepted in this analysis, nothing else.

**Same code as the API.** Each tool runs for the caller of the request through the functions behind `/v1/queries/*`: it loads schema and policy again, authorizes, compiles, checks the `plan_id` and writes the audit. The key therefore also needs `query:generate` and `query:execute`. The model sees the caller's schema only, and not the compiled text, which contains the tenant and the row conditions of the policy.

**A state machine with hard limits.** `decide` (ask the model), `act` (run its calls, one after another), `done`. Each call to the model is a step, including failed ones and corrections. Steps, tool calls, queries, rows, model tokens and time have maximums set by the operator. A request may lower them. A higher value is refused instead of cut, so that nobody relies on it. Tokens are counted at the provider, so those of `generate` count too. The deadline and a client that leaves cancel the running model call or database statement.

**Running out is a result.** Once the analysis has started, the answer is 200 with `status` `completed`, `clarification_needed` or `incomplete` and a reason. Queries, rows and steps so far are always there. What could not work from the start (scope, no policy, execution disabled) is an error before any model call.

**Observed, computed, inferred.**
- *Facts* are values of rows. The model points at a query, row and column; the gateway fills in the value. It cannot misquote.
- *Computed* values are differences, percentages, ratios and sums of facts. The gateway calculates them.
- *Inferences* are sentences of the model. The gateway looks for each number in the facts and computed values the sentence names, in the question and in the dates the queries were restricted to. What it does not find makes the inference `unsupported`. It is shown and marked, not removed: hiding it would hide what the model tends to do.

**Rows are not sent to an outside provider.** `QB_LLM_ALLOW_EXTERNAL` covers schema and questions, not data. With an external model or embedding server, the model learns the columns and the number of rows, unless the operator also sets `QB_AGENT_SEND_ROWS=true`. It can still name cells, so facts work without it; drill-down does not. The embedding server counts because a model that has seen rows may put values into its next question. `model.rows_shown` tells the caller.

**Strict answers.** The model returns one JSON envelope, parsed like that of query mode. Two corrections in a row are allowed, then the analysis ends as `invalid_output`.

## Consequences
- An analysis costs many model calls. The token limit is per request; there is no quota per tenant yet.
- The number check is narrow. It does not see a wrong sign ("rose" for "fell"), a wrong period, a wrong label, numbers in words, or a wrong cause. The model writes the labels of facts, though without numbers of its own.
- The gateway adds up what the model names. Whether two currencies or overlapping groups may be added is up to the model.
- Text in the schema or in rows can still steer which permitted queries run and what is concluded. It cannot widen what may be read.
- Steps run one after another. Two queries of one analysis may see different data if rows change in between.
- With rows withheld, the conclusions of the model are mostly about structure. The host can show the facts.

## Alternatives considered
| Option | Why not |
|---|---|
| Let `generate` make several queries | Query mode would lose its fixed order and its fixed cost |
| The provider's own tool calling | Differs between providers; the envelope works with the existing interface and the scripted provider |
| Let the model write numbers and check them afterwards | It would still be the source of the values. Pointing at a cell leaves nothing to check |
| Drop unsupported inferences, or fail | Hides the problem, or loses the facts with it |
| Cut limits that are too high | The caller would not notice |
| An error status when a limit is reached | The rows already read and paid for would be lost |
| A general agent framework | More than eight functions and a loop need, and more to trust |
| Stream the steps | Useful for long analyses; needs another response format. Left for later |
