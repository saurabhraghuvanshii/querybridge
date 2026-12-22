# Roadmap and backlog

Status: proposal (phase 20). Nothing here is promised or started. The order follows from what is least known, not from what is most fun to build. Hypotheses H1–H5 are in [positioning.md](positioning.md#hypotheses).

## First: learn something
| | What | Why now | Done when |
|---|---|---|---|
| 1 | Decide how to report security problems (the licence is MIT) | users need an address | `SECURITY.md` exists |
| 2 | Find the tables that search missed in the [first run with a model](../evaluation.md#first-run-with-a-model), then ask all 316 questions (about 32–89 USD) | 40 questions showed no advantage over text-to-SQL and are too few to decide | the intervals are narrow enough to say which is better, or that it does not matter |
| 3 | 200 real questions of one team, written before they see the product | tests H2: is the plan format enough? | share that can be written as a plan |
| 4 | One team with its own database, without help | tests H1 | it runs for a month, or we know why not |
| 5 | Security review by somebody else | the main claim is about isolation | findings are fixed or listed |

## Then: gaps already known
| Item | Size | Waits for |
|---|---|---|
| Calculated columns and named metrics (ratios, "revenue") | large, extends `qb.ir/v1` | 3 |
| Comparing two columns | small, extends the IR | 3 |
| Budget in tokens or money per tenant | medium | 2 |
| API keys without a restart, with an administration endpoint | medium | 4 |
| One command for datasource, schema and first policy | small | |
| Limits shared between gateways | medium | somebody with several |
| Migrations that work with the previous release | a rule and a test | first release |
| Separate database role for running and for migrating | small | |
| Deleting old audit entries and schema versions by setting | small | 4 |
| Vector index for datasources above 10,000 chunks | medium | somebody who has one |
| Shorter prompt for the plan format | small, needs 2 to judge | 2 |

## Adapters
Each must pass the [conformance suite](../adapters/authoring.md) and refuses what it cannot do. Details: [extension paths](../adapters/extension-paths.md).

| Target | State | What is missing |
|---|---|---|
| MongoDB | compiles; same rows as PostgreSQL for 76 of 78 shared queries | execution |
| EFL (example filter language) | compiles; 47 of 78, the rest refused | only an example |
| Kubernetes | prototype outside the gateway | a real API server |
| MySQL, SQL Server | not started | a compiler each; closest to what exists |
| Elasticsearch, REST/OpenAPI | described | an adapter; a mapping of fields |
| GraphQL | described | nested results in the contract |
| PromQL | described | an extension of the IR for time series |

## Managed service (H5)
A hosted control plane for schema versions, policy editing with review, evaluation runs and audit, while the gateway and the data stay with the customer. **Not before H1 and H4 are confirmed.** It would need: accounts and login, billing, separation of customers on the control plane, a protocol by which gateways fetch signed policies and keep working when the control plane is down, and somebody on call.

## For larger companies
Only when somebody asks with a contract: login by OIDC/SAML for administrators, policies imported from an existing system, audit export to a SIEM, secrets from Vault or a cloud's store, keys managed by the customer, a Helm chart, MCP over HTTP with OAuth.

## Not planned
Raw SQL from a model, writes, a general chat about a database, guessing instead of asking. These would remove what makes the rest trustworthy ([charter](charter.md)).
