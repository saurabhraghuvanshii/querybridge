# QueryBridge for MCP clients

`querybridge-mcp` lets an MCP client, such as a coding assistant or a chat application, use a QueryBridge gateway through tools. The client starts it and talks to it over stdin and stdout. It is a client of the gateway's `/v1` API and nothing more: it has no database connection and decides nothing itself. Decisions: [ADR 0023](adr/0023-mcp-server.md).

```
MCP client (with a model) ── stdio ── querybridge-mcp ── HTTP /v1 ── gateway ── datasource
```

## Before you start
- **It acts for one user.** Tenant, subject and roles are settings of the process. Everything the policy allows this user, the model on the other side can ask for. Use one process per user, and an [API key](api/README.md#1-get-an-api-key) of its own that has only this tenant and only the scopes below.
- **What tools return is read by the client's model**, which often runs at another company. Without further settings that is names and descriptions from the schema, questions and plans, but no rows. Plans can contain values that were registered as vocabulary, and enum labels. `QB_MCP_RETURN_ROWS=true` adds rows.
- Whoever can read the client's configuration can read the key. Prefer `QB_API_KEY_FILE`.

## Set up
```bash
make build        # bin/querybridge-mcp; the container image has it too, as /querybridge-mcp
```
Most clients take a configuration like this:
```json
{
  "mcpServers": {
    "querybridge": {
      "command": "/absolute/path/to/bin/querybridge-mcp",
      "env": {
        "QB_MCP_GATEWAY_URL": "http://127.0.0.1:8080",
        "QB_API_KEY_FILE": "/absolute/path/to/key",
        "QB_MCP_TENANT": "alpha_outfitters",
        "QB_MCP_SUBJECT": "alice",
        "QB_MCP_ROLES": "analyst"
      }
    }
  }
}
```

| Variable | Default | Notes |
|---|---|---|
| `QB_MCP_GATEWAY_URL` | `http://127.0.0.1:8080` | https, or http on a loopback address. Redirects are not followed |
| `QB_API_KEY` or `QB_API_KEY_FILE` | required | one of them |
| `QB_MCP_TENANT`, `QB_MCP_SUBJECT` | required | who the user is |
| `QB_MCP_ROLES` | none | comma-separated |
| `QB_MCP_RETURN_ROWS` | `false` | `true` offers `execute_query` and `analyze`, which **send stored data to the client's model** |
| `QB_MCP_RETURN_QUERY` | `false` | `true` adds the compiled query and its parameters to plans. They show the tenant and the conditions of the access policy |
| `QB_MCP_TIMEOUT` | `150s` | one request to the gateway |

At start it asks the gateway who it is. A wrong key, tenant or address ends the process with a message on stderr. The version is printed by `querybridge-mcp -version`.

## Tools
Only tools that can work are offered.

| Tool | Arguments | Scope | Returns |
|---|---|---|---|
| `list_datasources` | `cursor` | `datasources:read` | id, name, kind, description |
| `describe_datasource` | `datasource_id` | `datasources:read` | what queries on it can do; the rest is refused |
| `get_schema` | `datasource_id`, `resource` | `schema:read`, `datasources:read` | the tables the user may query, the first 200 with shortened descriptions and the others by name; or one of them with columns and relationships |
| `generate_query` | `datasource_id`, `question`, `max_rows` | `query:generate` | a plan with `plan_id`, or a question back. Costs a model call of the gateway |
| `validate_query` | `datasource_id`, `ir` | `query:generate` | a `plan_id`, or what is wrong with the plan |
| `execute_query` | `datasource_id`, `ir`, `plan_id` | `query:execute` and `QB_MCP_RETURN_ROWS` | rows. The gateway must have execution enabled |
| `analyze` | `datasource_id`, `question` | `analysis:run`, `query:generate`, `query:execute` and `QB_MCP_RETURN_ROWS` | an answer with facts and conclusions ([analyses](api/README.md#analyses)) |

- No tool takes a tenant, a user, a role, SQL or an address. Other arguments are refused.
- `plan_id` is optional in the API and required here: nothing runs that was not a visible result before.
- A failure is a tool error with the gateway's code, message, details and request ID as JSON.
- One result has at most 256 KiB. Rows beyond that are cut and `truncated` is `true`; anything else is refused with `response_too_large`.

## What it cannot do
- Registering datasources, changing schemas, vocabulary or policies. Use the API.
- Serving several users or remote clients. There is no HTTP transport, because that needs a login of its own.
- Making the client ask before it runs a tool. The tools are marked read-only, and some clients then run them without asking.
- Protecting the client's model from text in the schema or in rows. The server says that results are data, but a model may still follow what it reads there. The limits above hold regardless, so the damage is bounded by what the user may read, and by what other tools the client has.

## Demo: three domains
`make up && make demo-domains` runs [`examples/domains`](../examples/domains/main.go). It is a host with an embedded gateway, `querybridge-mcp` as its MCP server, and three datasources:

| Domain | Datasource | What happens |
|---|---|---|
| E-commerce | the synthetic shop in PostgreSQL | plan, then rows from the database |
| Enterprise DSL | the shop's orders behind [EFL](adapters/efl.md) | plan and compiled text; there is no EFL service to run it |
| Operations | Kubernetes pods, [prototype adapter](adapters/extension-paths.md#kubernetes) | plan, compiled list request, rows from a stand-in for the API server |

It also shows three refusals: an aggregate over pods, running without a `plan_id`, and another tenant with a known datasource id. The model's answers are scripted, so the demo says nothing about the quality of answers.
