# Observability and limits

For operators. Installing: [self-hosting](self-hosting.md); daily tasks and faults: [runbook](runbook.md). What the gateway reports about itself, how much of it one tenant can use, and what it does when something it depends on fails. Decisions: [ADR 0024](../adr/0024-reliability-and-observability.md). Measurements: [docs/benchmarks](../benchmarks/README.md). All variables: [development guide](../development.md#gateway-configuration).

## Traces and metrics
Off by default. The gateway exports with OpenTelemetry (OTLP over HTTP) to a collector of yours:
```
QB_TELEMETRY=otlp
OTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:4318
```
The standard `OTEL_*` variables apply. They are read from the environment of the process, also when the gateway is embedded.

| Variable | What the gateway does with it |
|---|---|
| `OTEL_EXPORTER_OTLP_*` | endpoint, headers, TLS, timeout, compression, as the OpenTelemetry SDK defines them. The protocol must be `http/protobuf`; another one stops the start |
| `OTEL_TRACES_EXPORTER`, `OTEL_METRICS_EXPORTER` | `otlp` (default) or `none` |
| `OTEL_TRACES_SAMPLER`, `OTEL_TRACES_SAMPLER_ARG` | `always_on` (default), `always_off`, `traceidratio`, also with `parentbased_`, which makes no difference (see below) |
| `OTEL_SERVICE_NAME`, `OTEL_RESOURCE_ATTRIBUTES` | added to everything; the name is `querybridge-gateway` otherwise |
| `OTEL_METRIC_EXPORT_INTERVAL`, `OTEL_BSP_*` | how often and in what batches |
| `OTEL_SDK_DISABLED=true` | off |

Traces contain error codes and timing of every tenant. Send them only to a collector you trust, and over TLS when it is on another machine. If the collector is down, the gateway logs `telemetry export failed`, drops the data and works as before.

**Trace context.** A valid `traceparent` header is accepted, so the gateway's spans appear in your application's trace. Its sampled flag is ignored: otherwise a client could have every request recorded, or none. The sampler decides for each request at random. `tracestate` and `baggage` are free text and are dropped. Nothing is sent on to the model provider or the embedding server.

**Embedded gateway.** It registers nothing globally and does not use the host's OpenTelemetry setup. If the host already has a span in the request's context, the gateway's spans go below it. The host's exporter and the gateway's then both report to their own collector.

### Spans
One for each `/v1` request, named after the method and route, for example `POST /v1/queries/generate`, and one for each step below it. `querybridge.outcome` is `ok` or an error code.

| Span | Step | Numbers |
|---|---|---|
| `authentication` | API key and principal | |
| `load` | schema and access policy; twice for `generate`, which checks for changes at the end | |
| `vocabulary` | registered terms | |
| `generation` | everything the engine does; the next six are below it | |
| `retrieval` | search for the relevant part of a large schema | |
| `embedding`, `vector_search` | the question's vector, and the search with it | `chunks` |
| `graph` | connecting tables and join routes; up to three times | |
| `model` | one call to the provider, by the engine or by the agent | `model.call`, `model.retry`, `model.repair`, `model.input_tokens`, `model.output_tokens` |
| `validation` | the query against schema and policy; outcome `invalid` or `denied` | |
| `compile` | the query in the datasource's language | |
| `audit` | writing the audit trail | |
| `execution` | running the query | `rows` |
| `analysis` | everything the agent of `/v1/analyses` does; the outcome says why it has no answer | `analysis.steps`, `analysis.tool_calls`, `analysis.queries` |
| `tool` | one tool call of the agent, with its name in `querybridge.tool`; the steps of `generate` and `execute` are below it | |

### Metrics
| Metric | Labels | Meaning |
|---|---|---|
| `http.server.request.duration` (histogram, s) | method, route, status, `error.type` | time to answer |
| `http.server.active_requests` | | requests in progress |
| `querybridge.stage.duration` (histogram, s) | `stage`, `outcome` | time per step, as the spans |
| `querybridge.error.responses` | route, `error.type` | error answers by API error code |
| `querybridge.generations` | `outcome` | how generations ended |
| `querybridge.model.tokens` | `provider`, `model`, `type` | tokens as the provider reported them |
| `querybridge.model.repairs` | | answers sent back to the model |
| `querybridge.limit.refusals` | `limit`, `reason` | requests refused: `requests`/`rate`, `generation`/`rate`, `tenant` or `total` |
| `querybridge.limit.in_use`, `querybridge.limit.max` | `limit` | slots of `generation` and `execution` |
| `querybridge.circuit.state` | `circuit` | `model`, `embedder`: 0 closed, 1 half open, 2 open |
| `querybridge.db.connections`, `.max` | `pool`, `state` | `metadata` and `execution` (all of its pools together) |
| `querybridge.db.waits`, `querybridge.db.wait.duration` | `pool` | how often and how long a request waited for a connection |
| `go.memory.used`, `go.goroutine.count` | | the process |

Worth an alert: a circuit that is open, `limit.refusals` that keep growing, `db.wait.duration` that grows faster than the clock, and `error.responses` with `internal_error`.

### What is left out
Spans, metrics and logs never contain a tenant, subject, role, question, value, query, table or column name, error message of a database, or DSN. Labels have few values, all of them constants, routes, codes or settings. A test sends marked text through every step and searches everything that comes out (`TestNothingPrivateIsObserved`); the integration script does the same with a real export.

So metrics cannot tell which tenant is slow or refused. Logs have the `datasource_id`, and a datasource belongs to one tenant. Who ran which query is in the [audit trail](../api/README.md#6-running-queries).

## Logs
JSON lines on stdout. Every line about a request has `request_id` (also in the `X-Request-Id` answer header), and with telemetry on `trace_id` and `span_id`. The access log names the `route`, not the path. Database errors are reduced to their SQLSTATE.

`request_id` is taken from the caller if it has at most 64 harmless characters. Callers must not put personal data in it. The first line after the start shows host, user and database of the metadata store, without the password.

**Changed in phase 16:** `path` became `route`, and `tenant` and `roles` were removed. Adjust searches that used them.

## Limits
All of them are on by default, counted in memory and **per gateway process**: with three replicas a tenant gets up to three times as much, and a restart starts from zero.

| Variable | Default | Above it |
|---|---|---|
| `QB_RATE_LIMIT` | 600 | requests of one tenant per minute, 0 for no limit: 429 `rate_limited` |
| `QB_GENERATION_RATE_LIMIT` | 60 | questions of one tenant per minute, 0 for no limit: 429 `rate_limited` |
| `QB_GENERATION_TENANT_CONCURRENCY` | 8 | questions of one tenant at the same time: 429 `rate_limited` |
| `QB_GENERATION_CONCURRENCY` | 32 | questions and analyses of all tenants at the same time: 503 `generation_busy` |

- The gateway refuses at once instead of queueing. The answer has a `Retry-After` header in seconds.
- A tenant can use a minute's worth in one go. It then comes back evenly.
- All API keys of a tenant share its limits. Requests without a valid key belong to no tenant and are not limited; that is the job of the proxy in front of the gateway.
- Set `QB_GENERATION_RATE_LIMIT` by cost: a question can take up to (`QB_LLM_MAX_REPAIRS` + 1) × (`QB_LLM_MAX_RETRIES` + 1) model calls. There is no limit by tokens or money.
- Running queries has limits of its own, `QB_EXECUTION_CONCURRENCY` and `QB_EXECUTION_TENANT_CONCURRENCY`.

## When something fails
| What | What callers get | What the gateway does |
|---|---|---|
| Model provider down, slow or throttling | 503 `engine_unavailable` or 504 `generation_timeout`, first after the retries. After `QB_BREAKER_FAILURES` failed calls in a row (5; 0 switches this off) at once, with `Retry-After` | does not call it for `QB_BREAKER_COOLDOWN` (30 s). Then one call finds out whether it works again, and everybody else still gets 503 |
| Embedding server down | answers with the warning `retrieval_degraded`: search by words only. Index refresh: 502 `embedding_failed` | the same, with a circuit of its own |
| Metadata store down | 503 `service_unavailable`, `/readyz` 503 | connects again by itself |
| Metadata store hangs, or no connection is free | the same after `QB_METADATA_TIMEOUT` (5 s) | `QB_METADATA_MAX_CONNS` bounds connections; see `querybridge.db.waits` before you raise it |
| Client gives up | | stops the model call or the database query and frees the slot |
| Slow client | connection closed after 5 s without complete headers (`QB_READ_HEADER_TIMEOUT`), 15 s without a complete body | others are not affected |

The circuit counts calls of all tenants together. Failures of the caller's making (a refused question, an answer that is too long, a client that gives up) do not count, but calls that time out do.
