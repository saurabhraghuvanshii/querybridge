# Comparison with other tools

What QueryBridge does differently from Vanna, Wren AI, DB-GPT and LangChain's SQL tooling, and where those are better. Everything about them was read on **2026-12-21** in their own repositories, at the commits below. Nothing was installed or measured, so this says what they document and contain, not how well they work.

"Not found" means: not found in the documentation or code read for this page. It does not mean that the feature does not exist. These projects change quickly; check the links before you rely on a row.

| Project | Version read | Commit |
|---|---|---|
| Vanna | [2.0.2](https://github.com/vanna-ai/vanna/releases/tag/v2.0.2) (2026-02-02) | [`365d061`][vanna] |
| Wren AI | [wren 0.19.0](https://github.com/Canner/WrenAI/releases/tag/wren-v0.19.0) (2026-12-18) | [`3aa3405`][wren] |
| DB-GPT | [0.8.3](https://github.com/eosphoros-ai/DB-GPT/releases/tag/v0.8.3) (2026-11-17) | [`95e9ea0`][dbgpt] |
| LangChain SQL tooling | [`langchain-community` 0.4.2](https://github.com/langchain-ai/langchain-community/releases/tag/libs%2Fcommunity%2Fv0.4.2) (2026-05-22), and the current [SQL agent guide][lc-guide] | [`f425a3e`][lcc], docs [`ef17e0b`][lc-docs] |
| QueryBridge | unreleased, phases 01 to 10 and this one | this repository |

**Two of the four are no longer maintained.** Vanna's repository is [archived](https://github.com/vanna-ai/vanna) since 2026-03-29 and read-only. `langchain-community`, which holds `SQLDatabase` and `SQLDatabaseToolkit`, was [sunset](https://github.com/langchain-ai/langchain-community/issues/674) and [archived](https://github.com/langchain-ai/langchain-community) on 2026-06-19. LangChain itself is active; its guide now shows how to write the SQL tools yourself.

## What each one is
| | Form | What comes out | Who runs the query |
|---|---|---|---|
| Vanna | Python library with FastAPI and Flask routes and a [web chat component][vanna-readme] | SQL, tables, charts and a summary | Vanna: [`RunSqlTool`][vanna-runsql] |
| Wren AI | Semantic engine with a CLI, for AI agents; the UI is a [commercial product][wren-edition] | SQL [planned against a model][wren-correct], dashboards | Wren: [connectors][wren-arch] |
| DB-GPT | [Self-hosted application][dbgpt-readme] and framework | SQL, reports, dashboards | DB-GPT: [`sql_query`][dbgpt-tool] |
| LangChain | Library; you [build the agent][lc-guide] | SQL and an answer | Your process, through the agent's tool |
| QueryBridge | Gateway plus SDK | A typed plan (`qb.ir/v1`) and a parameterized query | The host application. The gateway does not execute yet |

## Control over the query
| | Model writes | Checks before running | Values |
|---|---|---|---|
| Vanna | SQL text | Whether the user may [use the tool][vanna-perm]. A check of the SQL itself: not found. The PostgreSQL runner also [commits][vanna-pg] statements that are not a `SELECT` | In the SQL text; the tool takes [one string][vanna-args] |
| Wren AI | SQL over modelled names | Always refuses [writes][wren-policy]; optional [strict mode][wren-mcp] allows only modelled tables; dry-plan | Bound parameters for literals of agent SQL: not found |
| DB-GPT | SQL text | [One read-only statement][dbgpt-ro]. Dashboards also check [table and column lists][dbgpt-dash] | In the SQL text for `sql_query`; dashboard filters are [bound parameters][dbgpt-dash] |
| LangChain | SQL text | An [LLM call][lcc-toolkit] that looks for mistakes. The guide adds [human review][lc-guide] and calls its tools [demonstrations, not for production][lc-guide]; its JavaScript version also [blocks some keywords][lc-js] | In the SQL text; `SQLDatabase.run` accepts [parameters][lcc-db], but the [agent's tool][lcc-tool] does not pass any |
| QueryBridge | A plan with a closed list of operators, never SQL | Types, columns and joins against the registered schema, the access policy, what the target supports | Always parameters ([tested](../adapters/README.md#conformance-suite) for each adapter) |

## Users, tenants and rows
| | What is documented |
|---|---|
| Vanna | Identity goes through every layer, and tools can be limited to groups. The README says queries are "[automatically filtered per user permissions][vanna-readme]". In the code, the method for this [does nothing by default][vanna-transform]; you override it, and the [example][vanna-rls] edits the SQL as text |
| Wren AI | Row and column rules in the model. The project's pages differ on the edition: the [comparison page][wren-edition] lists rules in the model as open source and per-user rules, session properties and tenant isolation as commercial; the [README][wren-opencore] lists row and column security as commercial |
| DB-GPT | The README says its catalog flags "[are not row- or column-level authorization enforcement][dbgpt-safety]" and advises read-only accounts. Dashboards check [access to data sources][dbgpt-dash]. Row rules: not found |
| LangChain | The guide advises [database permissions as narrow as possible][lc-guide]. `SQLDatabase` can be limited to [some tables][lcc-db]. User or tenant rules: not found |
| QueryBridge | Tenant from the authenticated request, added to every table a query reads if the datasource has a `tenant_column`. [Policy](../policy/README.md) per role for tables, columns, rows and limits, applied before the model sees the schema and again to the finished query. Without a policy, only the tenant is enforced |

All of them, QueryBridge included, are safer with a restricted database account and row-level security in the database.

## Meaning, extension and operation
| | Vanna | Wren AI | DB-GPT | LangChain | QueryBridge |
|---|---|---|---|---|---|
| Business meaning | [Memory][vanna-memory] of earlier tool calls and free text | [Semantic model][wren-mdl]: metrics, relationships, views, plus searchable memory | [Semantic Center][dbgpt-readme]: metrics, synonyms, published versions | [Table definitions and sample rows][lc-guide] | Descriptions, synonyms, declared relationships and value aliases. **No metrics or calculated columns** |
| Extending | [Tools, hooks, runners][vanna-readme] | [Connectors][wren-arch], agent skills | [Plugins, skills, workflows][dbgpt-readme] | Any tool you write | [Adapters](../adapters/README.md), also from [your own module](../adapters/authoring.md) |
| Data sources | [10 named, "others"][vanna-readme] | [16 listed][wren-connect], "22+" in the README | [11 named][dbgpt-readme], 27 in its catalog | What [SQLAlchemy][lcc-db] supports | PostgreSQL, a subset for MongoDB, one example language |
| Languages | Python, web component | Python, [WebAssembly with TypeScript][wren-wasm], LangChain and Pydantic AI | [HTTP API, Python client][dbgpt-api] | Python; the guide also has JavaScript | HTTP API, TypeScript SDK |
| Self-hosting | Yes | Yes, for the open-source engine | Yes | It is a library | Yes; no hosted service exists |
| Licence | [MIT](https://github.com/vanna-ai/vanna/blob/365d0617c1a4567ffee1b19b40c27feb4206bfcf/LICENSE) | [Apache-2.0 code, CC BY 4.0 docs][wren-licence]; commercial editions | [MIT](https://github.com/eosphoros-ai/DB-GPT/blob/95e9ea01b2e6250d387f4219fdc1f22c9f22f422/LICENSE) | [MIT](https://github.com/langchain-ai/langchain-community/blob/f425a3ed1933173fb3694b81359d1519c4f82d36/LICENSE) | **None chosen yet**; without one, others have no permission to use it |
| Activity | Archived | Commits on the day of reading | Last commit 2026-12-16 | SQL package archived; LangChain released on the day of reading | One author, no release |

## Where they are clearly better
- **Finished products.** Wren AI, DB-GPT and Vanna give users answers, charts or dashboards. QueryBridge returns a plan and a query; the interface is your work.
- **Data sources.** Wren AI and DB-GPT cover the common warehouses. QueryBridge covers none of them.
- **Expressive power.** SQL can say things the plan cannot: window functions, unions, calculated values, arbitrary subqueries. QueryBridge refuses such questions.
- **Business metrics.** Wren AI and DB-GPT define "revenue" once for everyone. QueryBridge has nothing like it.
- **Maturity.** All four have releases, users and public issue trackers. QueryBridge has none of these.
- **Python.** Data teams mostly work there. QueryBridge has no Python SDK.

## What QueryBridge lacks
- **It is not shown to be more accurate.** In one run with 40 questions it was right on 35 and plain text-to-SQL on 37, which is no measurable difference ([run](../evaluation.md#first-run-with-a-model)). None of the products above was part of it.
- No release, no users, no outside security review.
- No execution through the gateway yet.
- Setting it up takes a gateway, a PostgreSQL database with pgvector and a registered schema. A library needs less ([measured steps](positioning.md#integration-friction)).

## Which one fits
| You want | Look at |
|---|---|
| Analysts asking questions of a warehouse, with agreed metrics | Wren AI |
| A self-hosted application for data analysis with agents | DB-GPT |
| Full control in Python, and you own the safety | LangChain, with tools you write |
| Search and filters inside your own multi-tenant product, where a wrong row is worse than a refused question | QueryBridge, once it has a release and an evaluation |

Semantic layers such as Cube and dbt's were not read for this page, so nothing is said about them.

[vanna]: https://github.com/vanna-ai/vanna/tree/365d0617c1a4567ffee1b19b40c27feb4206bfcf
[vanna-readme]: https://github.com/vanna-ai/vanna/blob/365d0617c1a4567ffee1b19b40c27feb4206bfcf/README.md#why-vanna-20
[vanna-runsql]: https://github.com/vanna-ai/vanna/blob/365d0617c1a4567ffee1b19b40c27feb4206bfcf/src/vanna/tools/run_sql.py#L56-L63
[vanna-perm]: https://github.com/vanna-ai/vanna/blob/365d0617c1a4567ffee1b19b40c27feb4206bfcf/src/vanna/core/registry.py#L97-L111
[vanna-transform]: https://github.com/vanna-ai/vanna/blob/365d0617c1a4567ffee1b19b40c27feb4206bfcf/src/vanna/core/registry.py#L113-L142
[vanna-rls]: https://github.com/vanna-ai/vanna/blob/365d0617c1a4567ffee1b19b40c27feb4206bfcf/examples/transform_args_example.py#L45-L87
[vanna-pg]: https://github.com/vanna-ai/vanna/blob/365d0617c1a4567ffee1b19b40c27feb4206bfcf/src/vanna/integrations/postgres/sql_runner.py#L86-L108
[vanna-args]: https://github.com/vanna-ai/vanna/blob/365d0617c1a4567ffee1b19b40c27feb4206bfcf/src/vanna/capabilities/sql_runner/models.py#L10-L13
[vanna-memory]: https://github.com/vanna-ai/vanna/blob/365d0617c1a4567ffee1b19b40c27feb4206bfcf/src/vanna/capabilities/agent_memory/base.py
[wren]: https://github.com/Canner/WrenAI/tree/3aa34050e3429cd041b61d37d896c0e49cdf79f4
[wren-edition]: https://github.com/Canner/WrenAI/blob/3aa34050e3429cd041b61d37d896c0e49cdf79f4/docs/core/concepts/oss_vs_commercial.md
[wren-opencore]: https://github.com/Canner/WrenAI/blob/3aa34050e3429cd041b61d37d896c0e49cdf79f4/README.md#open-core-whats-oss-whats-commercial
[wren-correct]: https://github.com/Canner/WrenAI/blob/3aa34050e3429cd041b61d37d896c0e49cdf79f4/docs/core/concepts/correctness.md
[wren-arch]: https://github.com/Canner/WrenAI/blob/3aa34050e3429cd041b61d37d896c0e49cdf79f4/docs/core/reference/architecture.md#connectors
[wren-policy]: https://github.com/Canner/WrenAI/blob/3aa34050e3429cd041b61d37d896c0e49cdf79f4/core/wren/src/wren/policy.py#L1-L11
[wren-mcp]: https://github.com/Canner/WrenAI/blob/3aa34050e3429cd041b61d37d896c0e49cdf79f4/docs/core/guides/mcp.md#what-a-query-may-read
[wren-mdl]: https://github.com/Canner/WrenAI/blob/3aa34050e3429cd041b61d37d896c0e49cdf79f4/README.md#semantic-layer-mdl
[wren-connect]: https://github.com/Canner/WrenAI/blob/3aa34050e3429cd041b61d37d896c0e49cdf79f4/docs/core/guides/connect.md
[wren-wasm]: https://github.com/Canner/WrenAI/blob/3aa34050e3429cd041b61d37d896c0e49cdf79f4/docs/core/sdk/overview.md
[wren-licence]: https://github.com/Canner/WrenAI/blob/3aa34050e3429cd041b61d37d896c0e49cdf79f4/LICENSE
[dbgpt]: https://github.com/eosphoros-ai/DB-GPT/tree/95e9ea01b2e6250d387f4219fdc1f22c9f22f422
[dbgpt-readme]: https://github.com/eosphoros-ai/DB-GPT/blob/95e9ea01b2e6250d387f4219fdc1f22c9f22f422/README.md#product-modules
[dbgpt-safety]: https://github.com/eosphoros-ai/DB-GPT/blob/95e9ea01b2e6250d387f4219fdc1f22c9f22f422/README.md#safety-and-execution-boundaries
[dbgpt-tool]: https://github.com/eosphoros-ai/DB-GPT/blob/95e9ea01b2e6250d387f4219fdc1f22c9f22f422/docs/docs/agents/modules/resource/tools/sql-query.md
[dbgpt-ro]: https://github.com/eosphoros-ai/DB-GPT/blob/95e9ea01b2e6250d387f4219fdc1f22c9f22f422/packages/dbgpt-app/src/dbgpt_app/openapi/api_v1/tools/sql_read_only.py#L18-L44
[dbgpt-dash]: https://github.com/eosphoros-ai/DB-GPT/blob/95e9ea01b2e6250d387f4219fdc1f22c9f22f422/docs/docs/design/dashboard.md#identity-authorization-and-execution
[dbgpt-api]: https://github.com/eosphoros-ai/DB-GPT/blob/95e9ea01b2e6250d387f4219fdc1f22c9f22f422/docs/docs/api/introduction.md
[lcc]: https://github.com/langchain-ai/langchain-community/tree/f425a3ed1933173fb3694b81359d1519c4f82d36
[lcc-toolkit]: https://github.com/langchain-ai/langchain-community/blob/f425a3ed1933173fb3694b81359d1519c4f82d36/libs/community/langchain_community/agent_toolkits/sql/toolkit.py#L95-L132
[lcc-tool]: https://github.com/langchain-ai/langchain-community/blob/f425a3ed1933173fb3694b81359d1519c4f82d36/libs/community/langchain_community/tools/sql_database/tool.py#L36-L59
[lcc-db]: https://github.com/langchain-ai/langchain-community/blob/f425a3ed1933173fb3694b81359d1519c4f82d36/libs/community/langchain_community/utilities/sql_database.py
[lc-docs]: https://github.com/langchain-ai/docs/tree/ef17e0b7485dc53c57f11a4468c1634db67179d4
[lc-js]: https://github.com/langchain-ai/docs/blob/ef17e0b7485dc53c57f11a4468c1634db67179d4/src/snippets/code-samples/sql-agent-sanitize-sql-js.mdx
[lc-guide]: https://github.com/langchain-ai/docs/blob/ef17e0b7485dc53c57f11a4468c1634db67179d4/src/oss/langchain/sql-agent.mdx
