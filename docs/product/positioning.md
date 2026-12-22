# Positioning

Status: draft for owner review (phase 18). Scope and non-goals are in the [charter](charter.md), other tools in the [comparison](comparison.md). There are no users yet, so everything about demand is a hypothesis.

## Who it is for
Teams that build a **multi-tenant product or admin console** and want their users to filter and look up records in their own words, where showing a wrong tenant's row is worse than refusing a question.

They have an application server that knows the user, a PostgreSQL database (or a search service with a filter language), and somebody who must approve what a model may do.

It is not for analysts exploring a warehouse, for shared business metrics, or for teams that want a finished chat or dashboard. The comparison names better choices for those.

## What is different, and the evidence
| Claim | Evidence | What is missing |
|---|---|---|
| The model never writes SQL. It fills in a typed plan, and a compiler writes the query | [IR](../ir/README.md), its corpus and fuzz tests | How often real models produce a right plan |
| Values are always parameters | Conformance suite for every adapter, including hostile values | |
| Tenant, columns and rows are enforced outside the model, on every table of the query | [Policy](../policy/README.md), tests on PostgreSQL 18 with row-level security as a second barrier | An outside security review |
| What cannot be expressed is refused, not approximated | Capability check before compiling; the suite probes each capability | How many real questions this refuses |
| One plan works on different systems | 76 of 78 shared queries give the same rows on MongoDB as on PostgreSQL (phase 10) | Larger data, other versions |
| Your own query language can be added from your own repository | [`examples/external-adapter`](../../examples/external-adapter) passes the suite as a separate Go module | An adapter written by somebody else |

Not claimed: better accuracy, lower cost, faster integration than other tools. None of these has been measured.

## Integration friction
Measured on 2026-12-21 by building a new host in an empty directory: a Node server that takes a question, asks the gateway and runs the returned query with `pg`. Only the [README](../../README.md), the [API guide](../api/README.md) and the [development guide](../development.md) were used. The data was the synthetic shop, the engine was the fake one.

| Step | Commands | Time |
|---|---|---|
| Start gateway and database, create a key (`make up`) | 1 | 54 s, base images already present |
| Build the SDK (`npm ci`, `npm run build`) | 2 | 3 s |
| New project, install the SDK from its folder, and `pg` | 3 | 2 s for the install |
| Register the datasource, read its schema, store a policy | 1 | below 1 s |
| Start the server, ask a question | 2 | below 1 s |

- **Host code: 34 lines**, not counting blank ones: 11 to set up once, 23 for the server, of which 3 are the call to the gateway, the clarification case and running the query. It worked at the first attempt.
- **This is a lower bound.** It was done by the coding agent that had just read the code, on a machine with Go, Node and Docker installed. The times are of the commands, not of reading or writing. A developer new to the project was not observed.
- **Not included:** a real model (key, `QB_LLM_ALLOW_EXTERNAL`, cost), an own PostgreSQL with pgvector for the metadata, a read-only role and a DSN for the own database, a real policy, a filter editor. In production these are most of the work.

What got in the way:
1. The SDK is private and unpublished. No document said how to install it in another project; the [SDK's README](../../sdk/typescript/README.md) now does.
2. The guide says to bind the parameters with the driver but does not show it. For `pg` it is `db.query(plan.query.text, plan.query.parameters.map((p) => p.value))`.
3. Three calls are needed before the first question (reference to the credentials, discovery, policy). A command that does all of it would remove the setup script.
4. A separate service and database are a lot for one search box. A gateway inside the host's own process (phase 11) addresses this for Go hosts only.

An external adapter took 254 lines including comments, against a service invented for the purpose. Its rows test needed 228 more for the stand-in service, which a real author would not write.

## Hypotheses
None of these is validated. "Refuted by" matters more than "confirmed by".

**H1. Embedding teams will accept a separate gateway to get enforcement outside the model.**
- Confirmed by: five teams with a multi-tenant product integrate it with their own data, without help, and keep it running for a month.
- Refuted by: most of them stop at the extra service, or say their database's row-level security is enough.

**H2. A plan with few operators covers most lookup questions.**
- Confirmed by: at least 80 % of 200 real questions, collected from one team's users before they see the product, can be written as a plan by hand.
- Refuted by: less than 60 %, or the missing ones are those the team cares about. Then calculated columns and metrics come before more adapters.

**H3. Reviewers approve it faster than text-to-SQL.**
- Confirmed by: two security reviewers read the threat model and accept it with changes to configuration only.
- Refuted by: they require a restricted database account and treat the rest as irrelevant.

**H4. The open-source core.** The gateway, SDK, policy engine, adapters and conformance suite are open. Outsiders then write adapters and find faults.
- Confirmed by: an adapter or a security report from somebody who was not asked, within six months of a release.
- Refuted by: only issues asking for support, and none from people who run it.

**H5. A managed control plane.** Companies pay for hosting what is not their data: schema versions, policy editing with review, evaluation runs, audit. The gateway stays with the customer.
- Confirmed by: three teams that already run the gateway sign a letter of intent with a price in it.
- Refuted by: they would rather have the metadata in their own database, as now, or their policies already live elsewhere.

H5 depends on H1 and H4. Building it first would test the wrong thing. If the policy engine or tenant isolation were kept out of the open part, the main reason to trust the project would be closed; that should be decided before anything is announced. The thresholds are proposals, chosen so that a result can be recognized; they are not forecasts.

## Questions for the owner
**Licence**
1. Which licence for the gateway? A permissive one is easiest to embed; a copyleft or source-available one protects a hosted offer but some companies refuse it. No `LICENSE` file exists, so today nobody else has permission to use, copy or change the code, even where they can read it.
2. The same licence for the SDK and `pkg/`? They are linked into other people's products, where a strict licence weighs more than on the gateway.
3. Contributions: a contributor agreement, a sign-off, or neither? This decides whether the licence can be changed later.
4. Who reviews the licences of the dependencies before a release?
5. Is the name free to use? Not checked.

**Business**
1. Is this meant to be a business, a portfolio project or a tool for one company? The hypotheses above only matter for the first.
2. Who are the first five teams to talk to?
3. Which part, if any, would be paid? See H5.
4. Who answers security reports, and how fast?
5. Is a live evaluation (phase 17) paid for before or after the first outside user? Without it no quality claim is possible.
