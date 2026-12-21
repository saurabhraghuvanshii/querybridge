# ADR 0014 — LLM intent pipeline: provider abstraction, structured envelope, validation-driven repair

Status: proposed (phase 06). Extended by [ADR 0015](0015-schema-and-vocabulary-retrieval.md): large schemas are now selected from instead of rejected, and the prompt is `intent/v2`.

## Context
Phases 04–05 built a typed IR, a strict validator and a deterministic compiler. Generate still had no real engine: only `unavailable` (503) and a keyword-matching `fake`. Phase 06 adds the step that turns natural language into IR with a model. Several things can go wrong at this step:
- malformed output (prose, code fences, truncated JSON);
- invented tables and columns;
- prompt injection in the question or in developer-written schema descriptions;
- provider outages, rate limits, hung requests and refusals;
- unbounded retries that burn money and time.

Retrieval (phase 07) and graph expansion (08) do not exist yet. The phase plan therefore asks for a **complete authorized schema baseline**. Later phases can measure retrieval against that baseline.

The owner chose Anthropic (Claude) as the first real provider. A scripted fake provider is used for every test.

## Decision
**Provider abstraction (`internal/llm`).**
- `Provider.Complete(ctx, Request) → Response`.
- A request holds a stable system prompt, alternating user/assistant turns, an optional output JSON schema and a token cap.
- Every failure is a typed `*llm.Error` with a kind:
  - `rate_limited`, `unavailable` and `timeout` are retryable;
  - `canceled`, `refused`, `truncated` and `misconfigured` are not.
- The error carries the HTTP status and `Retry-After`, never prompt or response text.
- Providers report whether they are `External()`.

**Anthropic adapter (`internal/llm/claude`), on the official Go SDK.**
- Default model `claude-opus-5-5`; effort `medium`. The model's own default is also medium, but it is set explicitly so a model change cannot alter it silently.
- Structured outputs (`output_config.format`) constrain the answer to the envelope schema.
- The system prompt is sent as a cached block (`cache_control: ephemeral`). It is byte-identical for a given schema, so repeated questions reuse the prefix.
- Server-side refusal fallbacks are on (`fallbacks: "default"`, beta `server-side-fallback-2026-07-01`). A refusal that survives them is `refused`.
- SDK retries are **off**: the pipeline owns retries, so budgets and deadlines are the same for every provider.
- Credentials are resolved by the SDK (`ANTHROPIC_API_KEY` or an `ant auth login` profile). They are never QueryBridge configuration and never logged.

**Fixed pipeline (`internal/intent`), with no autonomous tool use.**
1. **Prompt** `intent/v1`:
   - an embedded template (its hash is pinned by a test, so any edit forces a version bump), plus the **complete effective schema** rendered one JSON object per line;
   - hidden objects are already removed by the registry, and the datasource's `tenant_column` is omitted;
   - JSON encoding escapes `<`, `>` and `&`, so descriptions cannot close the `<schema>` fence;
   - the question is sent as a JSON string, so its newlines and markers stay data;
   - over `QB_LLM_MAX_PROMPT_BYTES` the request fails with 422 `prompt_budget_exceeded`. **The schema is never truncated.**
2. **Envelope.** The model must return exactly `{kind, ir, question, options, reason}`:
   - `kind` is `query`, `clarification` or `unsupported`;
   - the IR travels as a **string**, which keeps the provider schema flat, while the recursive IR is checked by our own parser.
   - Parsing is strict: one object, exactly those keys, no duplicate keys, no surrounding text, and per-kind field rules (clarification ≤300 characters, ≤10 options).
3. **Validation.** IR is checked with `GenerateInput.Check`. That is the same `Planner.Plan` (parse, validate, tenant-scoped compile) the handler runs afterwards, and the handler still re-checks the final IR, so the engine stays untrusted.
4. **Repair.** For a malformed envelope or invalid IR, the issues (JSON pointer, code, message; at most 20, messages ≤300 characters) go back to the model as a new user turn, at most `QB_LLM_MAX_REPAIRS` (default 2) times. Validator messages do not distinguish hidden objects from missing ones, so feedback reveals nothing the prompt did not.
5. **Retries and deadlines.**
   - Each provider call has `QB_LLM_ATTEMPT_TIMEOUT` (45 s); the whole generation has `QB_LLM_TIMEOUT` (60 s).
   - Transient failures are retried up to `QB_LLM_MAX_RETRIES` (2) times per call. The wait is the provider's `Retry-After`, else exponential backoff with full jitter (0.5 s base, 8 s cap).
   - The pipeline never sleeps past the deadline, and caller cancellation stops it at once.
   - The generate route extends its HTTP write deadline to `QB_LLM_TIMEOUT + 10 s`. The server-wide limit stays at 30 s.
6. **Fail closed.** Each outcome maps to one response:

   | Outcome | Response |
   |---|---|
   | Repairs exhausted or truncated output | 502 `generation_failed` |
   | Deadline exceeded | 504 `generation_timeout` |
   | Outage or rate limit after retries | 503 `engine_unavailable` |
   | Bad credentials, model or request | 503 `engine_unavailable`, logged at error level |
   | Refusal or `unsupported` | 422 `question_unsupported` (the model's reason is neither returned nor logged) |

   There is **no fallback** to the fake engine, to a previous answer or to partial IR.

**Provenance and logs.**
- Responses gain optional `generation {provider, model, prompt_version, calls, repairs}`.
- Logs record the outcome, counts, last issue codes, token usage and duration.
- Logs **never** record the question, the prompt or model text.

**Explicit approval for data egress.**
- `QB_ENGINE=model` requires `QB_LLM_PROVIDER`.
- `anthropic` refuses to start unless `QB_LLM_ALLOW_EXTERNAL=true`, because every request sends the effective schema and the question to Anthropic.
- `QB_LLM_BASE_URL` must be https (plain http only for loopback).
- The `fake` provider (`QB_LLM_FAKE_SCRIPT`) never leaves the process and marks responses `simulated: true`.

## Consequences
- Model output can at most produce a valid plan over visible, tenant-scoped data. Everything else is rejected before a caller sees it.
- The baseline sends the whole effective schema. Large schemas hit the budget and must hide objects with overrides until retrieval (07/08) narrows the prompt.
- No live model call has been made: correctness on real questions is **unmeasured**. The evaluation harness (phase 17) and an opt-in, budgeted live run are needed before any accuracy claim.
- Retries and repairs multiply cost: at most `(repairs+1) × (retries+1)` calls, bounded by the deadline. Rate and concurrency limits per tenant: [ADR 0024](0024-reliability-and-observability.md).
- A new runtime dependency: `github.com/anthropics/anthropic-sdk-go/v2` (official SDK; it brings OpenTelemetry API packages as indirect dependencies).

## Alternatives considered
| Option | Why not |
|---|---|
| Recursive IR JSON schema in the provider's structured output | Provider schema subsets differ and change; a flat envelope with IR as a string works everywhere, and our parser is the authority anyway |
| Tool/function calling for the answer | Forced tool choice is rejected on current Claude models; structured outputs are the documented way to get JSON |
| SDK-managed retries | Retry and deadline policy would differ per provider and could not be tested with the fake |
| Truncating or sampling the schema when it is large | The model would guess about what it cannot see; retrieval with measured recall is phases 07/08 |
| Returning the model's reason for unsupported questions | It is model text that the question can steer; a fixed message is safer |
| OpenAI-compatible adapter for local models | Deferred; the provider interface allows adding it without pipeline changes |
