# Demo walkthrough

**[Watch the video](assets/demo.mp4)** (3 minutes, no sound, captions in the picture). It was recorded on 2026-12-22 on the synthetic shop, and a real model (Claude Opus 5.5) answers in it. The model answers differently each time, so do not expect the same plans.

To do it yourself without a key:

About ten minutes on one machine. Everything is synthetic: shop data made by a script, and answers of a **fake engine or a scripted model**. The demo shows what the gateway checks, not how good a model is; say so when you show it.

## Prepare
Docker, Go and Node ([versions](development.md#prerequisites)). The first start downloads images and packages.
```bash
QB_EXECUTION=enabled make up     # database, gateway on 127.0.0.1:8080, development key
make playground                  # http://127.0.0.1:3000, keep it running
```

## 1. A question becomes a plan (2 minutes)
In the playground, act as the first user, choose `playground_shop_run` and ask: *orders over 100*.
- The page marks the plan as **simulated**. The fake engine only recognizes the table; it does not read "over 100", so there is no filter yet.
- Open "Where this comes from": schema version, policy revision, stages.
- The query has values only as parameters, and `$1` is the tenant. Nobody asked for that condition.

## 2. The user corrects it (2 minutes)
The condition is missing, so add it: "Add filter", field `total_amount`, greater than, 100. Then press "Run query". Each change goes back to the gateway, and the query on the page is always the one it compiled. The rows come from the database through a role that can only read.

## 3. Another user, other rights (2 minutes)
Switch "Acting as". The list of tables and columns changes, and the other tenant's user gets other rows. The browser never held a key or a tenant; it only sent the ID of a demo user.

## 4. What is refused (2 minutes)
```bash
export KEY=$(cat .local/dev-api-key)
q() { curl -s -X POST http://127.0.0.1:8080/v1/queries/validate -H "Authorization: Bearer $KEY" \
  -H "QB-Tenant: ${TENANT:-alpha_outfitters}" -H "QB-Subject: demo" -H "Content-Type: application/json" -d "$1"; echo; }
q '{"datasource_id":"x","ir":{},"tenant_id":"beta_books"}'     # forbidden_field: identity never comes from a body
TENANT=gamma_gadgets q '{"datasource_id":"x","ir":{}}'         # tenant_not_allowed: not a tenant of this key
```

## 5. Three systems through MCP (2 minutes)
```bash
make demo-domains
```
A scripted model asks PostgreSQL, a filter language and Kubernetes pods (a stand-in) through the MCP server. The end shows three refusals: counting pods, which that API cannot do; running without a plan; another tenant's datasource.

## 6. The evidence
```bash
go run ./cmd/qbeval offline -check     # 316 questions, seconds
```
Then the charts of the [engineering report](engineering-report.md#what-was-measured), above all what was **not** measured.

## Clean up
Stop the playground, then `make down`, or `docker compose down -v` to delete the data too.

## Questions that come up
| Question | Short answer |
|---|---|
| Is it better than text-to-SQL? | Not shown. On 40 questions the gateway was right on 35, plain SQL on 37; that is no measurable difference ([run](evaluation.md#first-run-with-a-model)). What it adds is enforcement, not accuracy |
| Can the model read other tenants? | It never sees them, and the compiler adds the tenant. The host application must say correctly who the user is |
| What if the plan is wrong but valid? | It runs, and is wrong. That is why it is shown |
| Which databases? | Runs on PostgreSQL. Compiles for MongoDB and EFL |
| Can I use it? | Yes, under the MIT licence. It is a pre-release without support |
