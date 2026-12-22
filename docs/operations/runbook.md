# Runbook

For the person who runs a gateway installed as in [self-hosting.md](self-hosting.md). Commands run in `deploy/`. [`scripts/rehearsal.sh`](../../scripts/rehearsal.sh) tests backup, restore, upgrade, rollback, blocking a key and deleting audit entries the way they are written here.

## What to keep safe
| What | Where | If it is lost |
|---|---|---|
| Datasources, schemas, vocabulary, policies, audit trail, search index | metadata database | restore a backup |
| API keys (hashes) | `keys/api-keys.json` | make new keys and distribute them |
| Settings, passwords, credentials of datasources | `.env`, `gateway.env`, `QB_CREDENTIALS_DIR` | set them again |

The gateway keeps no other state. Your own data stays in your databases.

## Backup
```bash
docker compose exec -T metadata-db pg_dump -U postgres -Fc querybridge_meta > backups/$(date +%F-%H%M).dump
```
It works while the gateway runs and is consistent. The file holds names from your schemas, access policies and who queried what, so protect it like the database. Copy the files of the table above too. Nothing here does this on a schedule: use cron, and **try a restore now and then**.

## Restore
Everything written since the backup is lost, audit entries included. Save the present state first if it can still be read.
```bash
docker compose stop gateway
docker compose exec -T metadata-db pg_restore -U postgres --clean --if-exists --create --exit-on-error -d postgres < backups/<file>.dump
docker compose up -d --wait
curl -s http://127.0.0.1:8080/readyz
```
This drops the database and creates it again. On a new server, run `docker compose up -d --wait metadata-db` first: roles are not part of the dump, and the first start creates them.

## Upgrade
1. Read the [API changelog](../api/CHANGELOG.md) and [what may change](../compatibility.md).
2. Build the new image. Make a **backup**: it is the only way back once a migration has run.
3. Set `QB_IMAGE` in `.env` and run `docker compose up -d --wait`. It applies migrations, then replaces the gateway. Questions fail for some seconds.
4. Check `/readyz` and ask a question whose answer you know.

Migrations only go forward. Old and new gateways cannot work side by side after one: the old one reports "not ready".

## Rollback
- **No migration in between** (`docker compose logs migrate` shows none applied): set the old `QB_IMAGE`, `docker compose up -d --wait`.
- **With a migration:** the old version refuses the database with `database is newer`. Set the old `QB_IMAGE`, then restore the backup made before the upgrade. Changes since then are lost, so decide soon after an upgrade.

## Settings
After a change in `gateway.env` or `.env` run `docker compose up -d --wait`. **`docker compose restart` keeps the old settings.**

## API keys
Keys are read at the start, so every change needs `docker compose restart gateway`.
- **Replace:** create a second key with `keygen` in the same file, restart, switch the application, then block the first.
- **Block one now:** set `"disabled": true` in its entry in `keys/api-keys.json` and restart. The ID is the part of the token between `qbk_` and the dot, and is in the audit trail.
- **Leaked:** block it, then look in the audit trail for its `key_id`.

## Something is wrong
| Sign | Likely cause | What to do |
|---|---|---|
| The gateway does not start | invalid settings; all are listed in the log | `docker compose logs gateway` |
| `/readyz` 503, `metadata_store` | database down, password wrong, or a migration missing or unknown | `docker compose ps`, `docker compose logs migrate metadata-db` |
| Every request 401 | no key file, or the key is unknown, expired or disabled | `QB_API_KEYS_FILE`, `disabled` and `expires_at` in the file |
| 403 `tenant_not_allowed`, `insufficient_scope` | the key does not have that tenant or scope | make a key that has it |
| 403 `policy_required` | the datasource has no policy | [store one](../policy/README.md) |
| 422 `question_unsupported` for all questions of a user | the policy grants the roles nothing | compare `GET /v1/whoami` with the policy |
| 429 `rate_limited`, 503 `generation_busy` | [limits](observability.md#limits) | wait for `Retry-After`; raise them if it lasts |
| 503 `engine_unavailable` | engine not set up, provider down, or its circuit is open | log line `model provider call failed` |
| 502 `generation_failed` more often | the model gives invalid plans | is the schema described well? Compare `generation.prompt_version` and model with before |
| Warning `search_index_stale` | schema or vocabulary changed | `POST …/search-index/refresh` |
| 502 `execution_failed` | role can write, or credentials wrong; the audit outcome says which | `querybridge pg check-role` |
| 504 `execution_timeout` | the query is too slow | index, or `require_filter` in the policy |

Ask callers for the `request_id` of the error; the log has it. What each part does when another fails is in the [observability guide](observability.md#when-something-fails).

**Suspected wrong access.** Set `QB_EXECUTION=disabled` in `gateway.env` and run `docker compose up -d --wait` (not `restart`): queries are then only written, not run. `GET /v1/whoami` must say `"execution_enabled": false`. Make a backup before you change anything else. The audit trail says who ran what against which policy revision.

## Audit trail
`qb_meta.execution_audit` refuses changes and is never emptied. To delete old entries, the owner has to lift that protection, in one transaction:
```sql
BEGIN;
ALTER TABLE qb_meta.execution_audit DISABLE TRIGGER execution_audit_no_change;
DELETE FROM qb_meta.execution_audit WHERE at < now() - interval '1 year';
ALTER TABLE qb_meta.execution_audit ENABLE TRIGGER execution_audit_no_change;
COMMIT;
```
Run it with `docker compose exec metadata-db psql -U postgres -d querybridge_meta`. Schema versions are never deleted either; watch the size of the database.
