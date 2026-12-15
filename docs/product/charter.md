# QueryBridge product charter

Status: draft for owner review (phase 01). Covers original proposal sections 1 and 2.

## Problem
Application teams want to let their users ask questions in natural language ("orders over $100 from gold customers last month") inside existing products. Direct text-to-SQL is hard to trust in that setting: models invent columns, join along wrong paths, inflate aggregates through fan-out joins, ignore tenant boundaries and can be steered by prompt injection. Teams end up either not shipping the feature or shipping something they cannot audit.

## Product
QueryBridge is **embeddable developer infrastructure** that turns natural language into **validated, typed query plans** for a developer's own data sources. It is not a database chatbot and it does not replace the host application's authorization.

Pipeline (target, delivered across phases 02–14): authenticated request → permission-scoped schema retrieval and vocabulary resolution → relationship-graph expansion → LLM produces a typed intermediate representation (IR) → structural, type and capability validation → policy enforcement → deterministic adapter compilation (PostgreSQL first) → query preview with parameters → optional restricted execution → results and editable filters.

Default mode is **generation-only**: QueryBridge returns IR plus a parameterized query; the host application decides whether and how to run it. Execution through the gateway is opt-in and restricted.

## Users
- **Integrating developer** — embeds QueryBridge via the TypeScript SDK or HTTP API into an admin console, internal tool or SaaS product.
- **End user of the host application** — types questions, reviews and edits the generated filters.
- **Platform / security reviewer** — needs to see that tenant isolation, field-level permissions and read-only execution hold regardless of model output.
- **Adapter author** — writes a trusted adapter for a custom enterprise filter DSL or another backend.

## User stories (v0.1 scope)
1. As an integrating developer, I can register a PostgreSQL datasource and get a versioned schema snapshot without exposing write credentials.
2. As an integrating developer, I can send a question with my server-side principal (user, tenant, roles) and receive IR, SQL text and bound parameters — never SQL with inlined values.
3. As an end user, I see the generated filters as editable chips and every edit is revalidated server-side.
4. As an end user, when my question is ambiguous ("revenue" across currencies, two possible join paths), I get a clarification instead of a guess.
5. As a security reviewer, I can verify that a model asking for another tenant's rows, a forbidden column, or a write is rejected before any query is compiled.
6. As a platform operator, I can run the gateway self-hosted with health/readiness endpoints, structured redacted logs and bounded resource use.
7. As an adapter author, I can implement the documented adapter contract and pass a conformance suite.
8. As an analyst (later phase), I can run a bounded multi-step analysis whose every step passes the same policy engine and whose output separates observed data from inferred explanation.

## Non-goals
- Not a general chat interface over a database, and not an autonomous agent with shell, network or raw-SQL tools.
- Not an authorization system: the host application's permissions stay authoritative; QueryBridge enforces what the host declares and fails closed.
- No interception of arbitrary application traffic and no bypassing of existing application APIs.
- No raw SQL or arbitrary expressions in the common IR; no promise that all backends share identical semantics.
- No write, DDL or administrative queries.
- No hosted/managed SaaS, billing or multi-region control plane in v1 (hypothesis only, see ADR index).
- Universal support for every database or query language — additional adapters are capability-scoped.
- No caching of sensitive result data by default.

## Success criteria (to be measured, not assumed)
Measured in phase 17 on a labeled synthetic dataset: result-set equivalence, field recall@K, clarification accuracy, policy rejection rate, invalid-query rate, token cost and latency percentiles, compared across direct text-to-SQL, full-schema prompt, RAG, graph expansion and typed IR + validation. No numbers are claimed before they are measured.

## Initial domain
E-commerce / admin search (customers, orders, order items, products, refunds) with synthetic multi-tenant fixtures. Analytics, enterprise custom DSL, infrastructure search and agent access follow in later phases.
