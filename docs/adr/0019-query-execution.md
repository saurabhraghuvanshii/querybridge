# ADR 0019 — Query execution and embedded gateway

Status: proposed (phase 11). Guide: [docs/api, "Running queries"](../api/README.md#6-running-queries). Replaces the statement in [ADR 0009](0009-deployment-modes-and-engines.md) that the gateway is never linked into the host's process.

## Context
Until now the gateway returned a query and the host ran it. Some hosts want the gateway to run it. This is the riskiest thing the gateway can do: it needs database credentials, and a mistake exposes or changes customer data.

## Decision
**Off by default.** `QB_EXECUTION=enabled` turns it on. Without it nothing changes: no credential is needed or read, and `execute` still answers 403 `execution_disabled`. A datasource must also be registered with `mode: "execution"`, so enabling the gateway does not affect existing ones.

**Only what the gateway just compiled.** `Planner.Authorize` validates the IR, applies the policy and compiles, for every request. The result is the only thing `Planner.Execute` accepts, and no other code can make one. A policy is always required, and through it a `tenant_column` or the explicit `allow_unscoped`.

**An optional interface, `adapter.Executor`.** PostgreSQL has it, MongoDB and EFL do not; for them `execute` answers `execution_disabled`. `qb.adapter/v1` is unchanged.

**The database checks too.** Each query runs in `pgguard.ReadTx`: read-only, always rolled back, with the tenant set for row-level security. Before a role is used, and again every 5 minutes, `pgguard.CheckRole` must find that it cannot write or bypass row-level security. `QB_EXECUTION_REQUIRE_RLS=true` also demands row-level security on every table; without it the gateway logs a warning.

**One pool per tenant and credential.** Two tenants never share a connection, even with the same role. Pools are created on first use, limited in size and number, and the one unused for longest makes room. The secret is read again for every query. A new one replaces the pool, a removed one closes it. Queries that already run finish.

**Refuse instead of queueing.** Above the limits, in total or per tenant, the answer is 503 `execution_busy` at once. One tenant cannot use up everybody's slots.

**Deadlines and cancellation.** There are limits for a statement, for waiting on a lock and in total. When the client disconnects or the gateway stops, the statement is cancelled in the database.

**Cut, and say so.** Rows and bytes are capped; `truncated` tells. The IR's `limit` is part of the query and does not count as truncation. The rest of a cut result is not read; that costs the connection. A single value larger than the byte cap is not loaded into memory.

**Lossless values.** Numbers that JavaScript would round become strings, decimals always are. The transaction fixes date, interval and float formats, so that settings of the role or server do not matter.

**Audit before running.** Each attempt is written to `qb_meta.execution_audit`: `started` before the query, `finished` after it, or `refused`. If `started` cannot be written, nothing runs. If only `finished` fails, the rows are still returned and the log has an error; the entry then shows an unknown outcome. The table refuses changes. It has no values, query text or questions.

**Little is told to the caller.** Database messages may quote data, so the answer has a code and a general sentence. The log has the reason and at most the SQLSTATE.

**Embedded as well as standalone.** `pkg/querybridge` gives a Go program the gateway as an `http.Handler`. Both use `internal/gateway`, so there is one set of checks. The host still sends an API key and the principal headers. The rest of the API is `internal/`, and hosts in other languages use the service.

## Evidence
Integration tests on PostgreSQL 18 for each point above; commands and results are in the phase report.

## Consequences
- The gateway holds datasource credentials when execution is enabled. Embedded, it shares them with the host's process.
- Two more writes to the metadata store per query. If it is down, nothing runs.
- `mode` and `credential_ref` cannot be changed later; register the datasource again.
- Connection poolers have not been tested. In transaction mode the settings survive, since they are local to the transaction, but the driver's prepared statements may not.
- The audit table grows. An administrator has to archive it, and must disable the trigger for that.

## Alternatives considered
| Option | Why not |
|---|---|
| Accept the SQL that `validate` returned | The client could change it. Signatures need keys and expiry, and the policy may have changed |
| Prepared statements or a pgx result cache | Plans cached per connection, trouble with poolers; queries are rarely repeated exactly |
| One pool per database role | Fewer connections, but tenants would share them |
| Queue when busy | Requests pile up behind slow queries; the caller can retry |
| A server-side cursor to stop at the cap | More round trips. Cancelling is enough, and a query's `limit` is at most 1000 |
| Stream rows | An error in the middle could not be reported with a status code. 1000 rows fit in memory |
| Numbers for all numerics | Rounds without telling |
| Write the audit after the query only | A crash would leave a query without a trace |
| Audit in the log | Can be lost, and cannot stop a query |
| Execution for MongoDB | A second driver and set of checks; no read-only transaction or row-level security behind it |
| A Go API with typed methods for embedding | A second contract to keep. The HTTP handler has the documented one |
