# ADR 0024 — Reliability and observability

Status: proposed (phase 16). Guide: [docs/operations/observability.md](../operations/observability.md). Measurements: [docs/benchmarks](../benchmarks/README.md).

## Context
An operator could not see where a slow answer lost its time. One tenant could use up the model for everybody. During an outage of the model provider every question waited for its retries. The search for the relevant part of a schema, and the loading of schema and policy, had never been measured.

## Decision
**OpenTelemetry, off by default.** `QB_TELEMETRY=otlp` exports traces and metrics over OTLP/HTTP; the standard `OTEL_*` variables configure it. The gateway registers nothing globally, so an embedded one leaves the host's setup alone, and no library starts to trace through it.

**Private data is kept out where telemetry is made.** `internal/telemetry` offers only names, codes and counts: a stage, an outcome that must look like an error code, a number. There is no way to add a free text. The log handler drops tenant, subject and roles, and database errors are reduced to their SQLSTATE. Metrics therefore have no label for the tenant.

**A caller's trace context is linked, not obeyed.** `traceparent` gives the parent span. Its sampled flag is ignored, `tracestate` and `baggage` are dropped, and nothing is passed on to the model or the embedding server.

**Refuse instead of queueing**, as for execution. A tenant has a rate of requests, a rate of questions and a number of questions at once; the gateway has a number of questions at once for everybody. The answer comes at once, 429 `rate_limited` when the tenant is the reason and 503 `generation_busy` when it is not, with `Retry-After`. An analysis (ADR 0021) takes one slot and counts as one question, although it may call the model many times: its own token and step limits bound it.

**Circuit breakers for the model and the embedder.** After 5 failed calls in a row the gateway stops calling for 30 seconds, then lets one call try. Questions fail at once with `engine_unavailable`; without the embedder they go on with a search by words. The breaker counts calls, so it also counts retries. Refused requests and canceled calls do not count, since they say nothing about the provider's health.

**A deadline for the metadata store.** Every route has one (`QB_METADATA_TIMEOUT`, 5 seconds). A database that hangs is answered with 503 like one that is gone.

**In memory, per process.** Limits and circuits are not shared between replicas and start from zero after a restart.

**Exact vector search stays.** It returns the right 40 chunks for every caller, whatever the policy hides. Up to 2,000 chunks no index setting that returns 40 was faster at the median, and with 10,000 it takes about 40 ms. An index over all datasources returns too few rows unless it keeps searching, and it is slower on small datasources when it does. With 50,000 chunks, the maximum, an index is 6 to 9 times faster. *Look again* when datasources with more than 10,000 chunks are common: then a partial HNSW index for each such datasource and embedding model.

**No cache.** Reading the policy takes under 0.5 ms. Loading the schema, twice for a question, costs 3–5 ms with 6 tables and 70–80 ms with 200, next to a model call. A cached policy would delay a revocation. *Look again* when schemas with 1,000 tables or more are common, where it costs a third of a second and more. First compare versions at the end instead of loading everything a second time. If that is not enough, keep decoded snapshots in memory by their content hash. A cache of anything that depends on a caller or a model needs tenant, datasource, schema, policy, model and prompt versions in its key. Rows are never cached.

**No Redis.** The time goes into decoding, checking and merging in the gateway, not into the database. Redis would add a copy of customers' metadata to protect, and save little. Limits shared between replicas would be a reason; nobody needs them yet.

**Defaults.** 600 requests and 60 questions a minute and 8 questions at once per tenant, 32 questions at once in total, 4 connections to the metadata store. With these, 256 clients that never stop asking leave the answers that are given at a p95 of about half a second with a model that takes 200 ms. More connections only help above 32 questions at once.

## Evidence
[Benchmarks](../benchmarks/README.md) with raw results. `TestNothingPrivateIsObserved` sends marked text through every step and searches all spans, metrics and logs; the integration script does the same with a real export. Commands and results are in the phase report.

## Consequences
- 429 on every route and `generation_busy` are new for clients. The SDK gives `retryAfterSeconds`.
- An operator cannot see from metrics which tenant is refused; the logs have the datasource.
- One tenant whose questions make the provider time out can open the circuit for everybody. A circuit per tenant would find a real outage once for each of them.
- The limits count questions, not tokens or money.
- With N replicas a tenant gets up to N times its limits.
- Log lines lost `path`, `tenant` and `roles`; searches that used them must change.
- New dependencies: the official OpenTelemetry modules for Go.

## Not measured
A real model, a real embedding server, how often tenants ask the same question, a second gateway, and a metadata store on another machine. A cache of question embeddings depends on the first three, so it was not decided on numbers but left out as unproven.

## Alternatives considered
| Option | Why not |
|---|---|
| Prometheus endpoint | One more port to protect; a collector can offer it |
| Tenant as a hash in labels | Can be guessed from a list of tenants, and makes as many series as there are tenants |
| Automatic instrumentation of HTTP and pgx | Records paths, query text and addresses by default |
| Follow the caller's sampled flag | A client could have everything recorded, or hide |
| Queue when busy | Requests pile up behind slow model calls; the caller can retry |
| Limits in PostgreSQL or Redis | A write for every request, and a new way to fail |
| Breaker around the whole question | Wrong queries of the model would look like an outage |
| HNSW or IVFFlat over all datasources | Loses rows under the filter, needs one vector size, 391 MiB for 100,000 chunks |
