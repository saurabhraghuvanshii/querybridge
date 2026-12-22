# Self-hosting

How to install a gateway for real use, on one host with Docker. The files are in [`deploy/`](../../deploy/compose.yaml), and [`scripts/rehearsal.sh`](../../scripts/rehearsal.sh) runs these steps. For development use `make up` instead ([development guide](../development.md)). Running it afterwards: [runbook](runbook.md).

**Before you decide.** There is no released version, nobody outside has reviewed the security, and a real model was only tried on 40 synthetic questions ([limitations](../engineering-report.md#limitations)).

## What you need
- Docker with Compose v2. Without Docker: the two binaries from `make build` (Go 1.26) and a PostgreSQL 18 with the `vector` extension. Other versions of PostgreSQL are not tested as metadata store.
- A reverse proxy that terminates TLS. The gateway speaks plain HTTP and listens on `127.0.0.1` only.
- An application of yours that knows who the user is. The gateway trusts the tenant, subject and roles that this application sends, within the tenants of its API key.

## Install
**1. Build the image.** Nothing is published, so it comes from a checkout:
```bash
docker build -t querybridge-gateway:0.1.0 \
  --build-arg VERSION=0.1.0 --build-arg COMMIT="$(git rev-parse HEAD)" .
```
It has both programs, runs as a user without rights and has no shell. Licences of what is linked in are in `/licenses` ([list](../third-party.md)).

**2. Settings.**
```bash
cd deploy
umask 077
cat > .env <<EOF
QB_IMAGE=querybridge-gateway:0.1.0
QB_META_PASSWORD=$(openssl rand -hex 24)
QB_POSTGRES_PASSWORD=$(openssl rand -hex 24)
EOF
cp gateway.env.example gateway.env    # then edit it
```
Git ignores both files. The passwords must be made of letters and digits, since one becomes part of a URL. They are set when the database is created; changing the file later does not change them.

**3. API key.** One key per application, with only the tenants and scopes it needs ([scopes](../api/README.md#1-get-an-api-key)), and one for yourself to set things up:
```bash
mkdir keys backups
docker run --rm --user "$(id -u):$(id -g)" -v "$PWD/keys:/keys" querybridge-gateway:0.1.0 \
  keygen -keys-file /keys/api-keys.json -app my_app -tenant my_tenant -scope datasources:read -scope query:generate
docker run --rm --user "$(id -u):$(id -g)" -v "$PWD/keys:/keys" querybridge-gateway:0.1.0 \
  keygen -keys-file /keys/api-keys.json -app administration -tenant my_tenant -scope datasources:read -scope datasources:write \
  -scope schema:read -scope schema:write -scope policy:read -scope policy:write -scope query:generate
chmod 755 keys; chmod 644 keys/api-keys.json
```
Each token is printed once. The file has only hashes; the gateway's user must be able to read it.

**4. Start.**
```bash
docker compose up -d --wait
curl -s http://127.0.0.1:8080/readyz     # {"status":"ready",…}
```
This starts the metadata database without a published port, applies the migrations and then starts the gateway.

**5. Your data.** With the administration key, register a datasource, its schema and an access policy: [API guide](../api/README.md#4-registering-a-schema), [policies](../policy/README.md).

## Settings to decide
`gateway.env.example` starts with the careful choice for each. All variables: [development guide](../development.md#gateway-configuration).

| Setting | Recommended | Why |
|---|---|---|
| `QB_REQUIRE_POLICY` | `true` | without it, a datasource without a policy shows every column to every user of the tenant |
| `QB_ENGINE` | `model` once approved | it sends schema metadata and questions to the provider. `fake` is for development |
| `QB_EXECUTION` | `disabled` if your application can run queries itself | otherwise the gateway needs credentials of your database |
| `QB_EXECUTION_REQUIRE_RLS` | `true` with execution | a second barrier between tenants, in the database ([how](../api/README.md#6-running-queries)) |
| `QB_AGENT`, `QB_AGENT_SEND_ROWS` | off | the second sends rows of your data to the model |
| `QB_TELEMETRY` | `otlp`, to your own collector | [observability](observability.md) |

**Database roles for execution.** Create a role that can only read, and check it with `querybridge pg check-role -schema <schema> -strict`.

## In front of the gateway
- Terminate TLS, and let only your application's servers reach it. Browsers never call it.
- Limit requests without a valid key there. The gateway limits per tenant, so it cannot limit those.
- Read timeout: longer than the longest answer. That is `QB_LLM_TIMEOUT` + 10 s (70 s) for a question, more with `options.execute`, and `QB_AGENT_TIMEOUT` + 10 s (130 s) for an analysis.
- `/healthz` says that the process lives, `/readyz` that it can work. Both need no key; keep them internal.

## Another database, or several gateways
- **Your own PostgreSQL.** Run the statements of [`deploy/initdb/10-metadata.sh`](../../deploy/initdb/10-metadata.sh) as a superuser, set `QB_METADATA_DATABASE_URL` with `sslmode=verify-full`, and run `querybridge migrate` before each new version. Poolers such as PgBouncer are not tested.
- **Several gateways** can share one metadata database. Limits and circuit breakers count per process, and all need the same key file. This has not been tested under load.
- **Inside a Go program:** [`examples/embedded`](../../examples/embedded/main.go).
- **For MCP clients:** [mcp.md](../mcp.md).
