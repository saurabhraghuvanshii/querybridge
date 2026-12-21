# ADR 0020 — One pipeline from question to rows

Status: proposed (phase 12). Guide: [docs/api, "From question to rows"](../api/README.md#from-question-to-rows-in-one-request).

## Context
Retrieval, generation, validation, policy, compilation and execution all exist. A host that wants rows had to call `generate` and then `execute`, and an answer did not say which steps had run or how long they took.

## Decision
**A fixed order.** schema → retrieval → generation → recheck → validation → policy → compilation, and execution if asked for. The model is only called in `generation`. It cannot choose, skip or repeat a stage.

**An option, not an endpoint.** `options.execute: true` on `generate` also runs the query. The gateway calls the same function as `POST /v1/queries/execute`, with the generated IR and its `plan_id`. So the query is loaded, authorized, compiled and audited again, and there is still one way to the executor. If the schema or policy changed in between, the answer is `plan_changed`.

**It needs both scopes.** `query:generate` and `query:execute`.

**Refuse before paying.** What could not run whatever the query is (missing scope, no policy, execution disabled, datasource not for execution) is refused before a model is called.

**Keep the plan if only running it failed.** The answer is then 200 with the plan and `execution.status: "error"`, with the code and message `execute` would have given. The model call has been paid for, and the host can show the plan and try again. Every earlier failure stays an error response without a plan.

**Say what ran.** `stages` lists each completed stage with its duration. The versions are where they were: `schema` (snapshot, overrides, hash), `policy` (revision, hash), `generation` (provider, model, prompt version, calls, repairs, retrieval) and `plan_id`.

**`mode` says what was asked for.** `execution` with the option, otherwise `generation_only`.

## Consequences
- Nobody reviews such a query before it runs. It may answer another question than the one asked, within what the caller may read. Show the plan with the rows. The playground does not use the option; it keeps "review, then run".
- Schema and policy are read three times per request: for generation, for the recheck and for execution. This is what makes a change in between count.
- An error response has no stages; its code tells the stage ([table](../api/README.md#from-question-to-rows-in-one-request)).

## Alternatives considered
| Option | Why not |
|---|---|
| A new endpoint `/v1/queries/run` | Same request and answer, second contract |
| Hand the compiled plan to the executor directly | Saves one compilation, and is a second path past the checks |
| An error status when only execution failed | The plan would be lost |
| Return the partial stages with errors | The error format is the same for all endpoints, and the code is enough |
| Tracing spans instead of `stages` | For operators, not for the caller. They come with telemetry |
