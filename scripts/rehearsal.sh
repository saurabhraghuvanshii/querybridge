#!/usr/bin/env bash
# Rehearses a release the way an operator meets it (docs/release.md).
#
#  1. copies the working tree, without anything Git ignores, and builds the
#     image there from nothing
#  2. installs it with deploy/ and the commands of docs/operations/self-hosting.md
#  3. backs up and restores the metadata database
#  4. upgrades from an older commit, then goes back with the backup
#
# Uses its own compose project and removes everything on exit. Pushes nothing.
#
# Usage: scripts/rehearsal.sh [--clean]
#   --clean  also run scripts/check.sh in the copy with an empty home, Go cache
#            and npm cache (downloads everything again)
#   QB_REHEARSAL_OLD   commit to upgrade from; default: the last one before the
#                      newest migration
set -euo pipefail
source "$(dirname "$0")/lib.sh"
cd "$ROOT_DIR"

CLEAN=0
for arg in "$@"; do
  case "$arg" in --clean) CLEAN=1 ;; *) fail "unknown argument: $arg" ;; esac
done
require docker; require git; require node; require curl

export COMPOSE_PROJECT_NAME="${QB_REHEARSAL_PROJECT:-querybridge-rehearsal}"
export QB_GATEWAY_PORT="${QB_REHEARSAL_PORT:-18090}"
NEW_IMAGE="$COMPOSE_PROJECT_NAME:new"
OLD_IMAGE="$COMPOSE_PROJECT_NAME:old"
WORK="$(mktemp -d)"
URL="http://127.0.0.1:$QB_GATEWAY_PORT"

cleanup() {
  local code=$?
  log "teardown (removing containers, volumes and images of '$COMPOSE_PROJECT_NAME')"
  if [ -f "$WORK/new/deploy/.env" ]; then
    [ "$code" -eq 0 ] || (cd "$WORK/new/deploy" && docker compose logs --tail 20 || true)
    (cd "$WORK/new/deploy" && docker compose down -v --remove-orphans >/dev/null 2>&1) || true
  fi
  docker image rm "$NEW_IMAGE" "$OLD_IMAGE" >/dev/null 2>&1 || true
  chmod -R u+w "$WORK" 2>/dev/null || true # the Go module cache is read-only
  rm -rf "$WORK"
  exit "$code"
}
trap cleanup EXIT

json() { node -e 'let s="";process.stdin.on("data",d=>s+=d).on("end",()=>console.log(process.argv[1].split(".").reduce((o,k)=>o?.[k],JSON.parse(s))))' "$1"; }

log "a copy of the working tree, without ignored files"
mkdir "$WORK/new" "$WORK/old"
git ls-files -z -co --exclude-standard | while IFS= read -r -d '' f; do [ -e "$f" ] && printf '%s\0' "$f"; done | tar --null -T - -cf - | tar -xf - -C "$WORK/new"
[ ! -e "$WORK/new/.plan" ] && [ ! -e "$WORK/new/.local" ] || fail "ignored files in the copy"
COMMIT="$(git rev-parse HEAD)"
[ -z "$(git status --porcelain)" ] || COMMIT="$COMMIT-dirty"
echo "$(find "$WORK/new" -type f | wc -l) files, commit $COMMIT"

if [ "$CLEAN" -eq 1 ]; then
  log "scripts/check.sh in the copy, with an empty home and empty caches"
  mkdir "$WORK/home"
  (cd "$WORK/new" && env -i PATH="$PATH" HOME="$WORK/home" TERM=dumb scripts/check.sh)
  # Its build output is not part of the copy that is installed below.
  rm -rf "$WORK/new/bin" "$WORK/new/sdk/typescript/dist" "$WORK/new/sdk/typescript/node_modules" "$WORK/new/playground/node_modules" "$WORK/new/playground/.next"
fi

log "image from nothing"
docker build --no-cache -q -t "$NEW_IMAGE" --build-arg VERSION=0.0.0-rehearsal --build-arg COMMIT="$COMMIT" "$WORK/new"
version="$(docker run --rm "$NEW_IMAGE" -version)"
[ "$version" = "querybridge-gateway 0.0.0-rehearsal ($COMMIT)" ] || fail "version: $version"
docker run --rm --entrypoint /querybridge-mcp "$NEW_IMAGE" -version
[ "$(docker image inspect -f '{{.Config.User}}' "$NEW_IMAGE")" = "nonroot:nonroot" ] || fail "the image does not run as nonroot"
if docker run --rm --entrypoint /bin/sh "$NEW_IMAGE" -c true 2>/dev/null; then fail "the image has a shell"; fi
docker create --name "$COMPOSE_PROJECT_NAME-files" "$NEW_IMAGE" >/dev/null
docker cp -q "$COMPOSE_PROJECT_NAME-files:/licenses" "$WORK/licenses"
docker rm "$COMPOSE_PROJECT_NAME-files" >/dev/null
echo "ok: $version, nonroot, no shell, $(find "$WORK/licenses" -type f | wc -l) licence files, $(docker image inspect -f '{{.Size}}' "$NEW_IMAGE") bytes"

OLD="${QB_REHEARSAL_OLD:-}"
if [ -z "$OLD" ]; then
  newest="$(git ls-files 'internal/metastore/migrations/*.sql' | sort | tail -n1)"
  OLD="$(git log --format=%H --diff-filter=A -- "$newest" | tail -n1)^"
fi
OLD="$(git rev-parse --verify "$OLD^{commit}")"
log "image of the older commit $OLD"
git archive "$OLD" | tar -xf - -C "$WORK/old"
docker build -q -t "$OLD_IMAGE" --build-arg VERSION=0.0.0-old --build-arg COMMIT="$OLD" "$WORK/old"

log "install the older version with deploy/ (self-hosting guide)"
cd "$WORK/new/deploy"
write_env() { # image
  printf 'QB_IMAGE=%s\nQB_META_PASSWORD=%s\nQB_POSTGRES_PASSWORD=%s\nQB_GATEWAY_PORT=%s\n' "$1" "$META_PW" "$PG_PW" "$QB_GATEWAY_PORT" > .env
}
umask 077
META_PW="$(node -p 'crypto.randomBytes(24).toString("hex")')"
PG_PW="$(node -p 'crypto.randomBytes(24).toString("hex")')"
write_env "$OLD_IMAGE"
cp gateway.env.example gateway.env
mkdir keys backups
KEY="$(docker run --rm --user "$(id -u):$(id -g)" -v "$PWD/keys:/keys" "$OLD_IMAGE" keygen -keys-file /keys/api-keys.json \
  -app rehearsal -tenant alpha_outfitters -scope datasources:read -scope datasources:write -scope query:generate \
  -scope schema:read -scope schema:write -scope policy:read -scope policy:write)"
chmod 755 keys; chmod 644 keys/api-keys.json # hashes only; the container runs as another user
docker compose up -d --wait 2>&1 | tail -n 3

call() { # method path [body]; prints the body, fails on an error status
  curl -sS --fail-with-body -X "$1" "$URL$2" -H "Authorization: Bearer $KEY" -H "QB-Tenant: alpha_outfitters" -H "QB-Subject: operator" \
    -H "QB-Roles: analyst" -H "Content-Type: application/json" ${3:+--data-binary "$3"}
}
ready() { curl -s -o "$WORK/ready.json" -w '%{http_code}' "$URL/readyz"; }
migrations() { docker compose exec -T metadata-db psql -XAt -U postgres -d querybridge_meta -c 'SELECT count(*) FROM qb_meta.schema_migrations'; }
backup() { # file
  docker compose exec -T metadata-db pg_dump -U postgres -Fc querybridge_meta > "$1"
}
restore() { # file
  docker compose stop gateway >/dev/null 2>&1
  docker compose exec -T metadata-db pg_restore -U postgres --clean --if-exists --create --exit-on-error -d postgres < "$1"
}
# Everything in the metadata database, as one hash.
contents() {
  docker compose exec -T metadata-db sh -c 'pg_dump -U postgres --data-only --inserts --restrict-key=x querybridge_meta' | sha256sum | cut -d' ' -f1
}
PLAN='{"version":"qb.ir/v1","resource":"shop.orders","limit":5,"select":[{"field":{"column":"id"}}]}'
check_plan() { # what this caller must get: a query on the tenant, and no email of a customer
  local ok
  ok="$(call POST /v1/queries/validate "{\"datasource_id\":\"$DS\",\"ir\":$PLAN}")"
  [ "$(echo "$ok" | json valid)" = true ] && [ "$(echo "$ok" | json policy.revision)" = 1 ] || fail "validate: $ok"
  echo "$ok" | grep -q '"value":"alpha_outfitters"' || fail "no tenant in the query: $ok"
  [ "$(call POST /v1/queries/validate "{\"datasource_id\":\"$DS\",\"ir\":{\"version\":\"qb.ir/v1\",\"resource\":\"shop.customers\",\"limit\":5,\"select\":[{\"field\":{\"column\":\"email\"}}]}}" | json valid)" = false ] || fail "the policy is not applied"
}

[ "$(ready)" = 200 ] || fail "not ready: $(cat "$WORK/ready.json")"
DS="$(call POST /v1/datasources '{"name":"shop","kind":"postgresql","tenant_column":"tenant_id"}' | json id)"
curl -sS --fail-with-body -o /dev/null -X POST "$URL/v1/datasources/$DS/schema/snapshots" -H "Authorization: Bearer $KEY" -H "QB-Tenant: alpha_outfitters" \
  -H "QB-Subject: operator" -H "Content-Type: application/json" --data-binary @"$WORK/new/test/integration/testdata/shop_schema.golden.json"
call PUT "/v1/datasources/$DS/policy" '{"revision":0,"policy":{"format":"qb.policy/v1","rules":[{"id":"a","roles":["analyst"],"resources":{"shop.orders":{"columns":["id","status"]}}}]}}' >/dev/null
check_plan
[ "$(curl -s -o /dev/null -w '%{http_code}' "$URL/v1/whoami")" = 401 ] || fail "answers without a key"
OLD_MIGRATIONS="$(migrations)"
echo "ok: ready with $OLD_MIGRATIONS migrations; datasource, schema and policy stored; plan refused outside the policy"

log "backup, then upgrade"
backup backups/before.dump
BEFORE="$(contents)"
write_env "$NEW_IMAGE"
docker compose up -d --wait 2>&1 | tail -n 2
[ "$(ready)" = 200 ] || fail "not ready after the upgrade: $(cat "$WORK/ready.json")"
NEW_MIGRATIONS="$(migrations)"
[ "$NEW_MIGRATIONS" -gt "$OLD_MIGRATIONS" ] || fail "the older commit has the same migrations; choose another with QB_REHEARSAL_OLD"
check_plan
call POST /v1/datasources '{"name":"after-the-upgrade","kind":"postgresql"}' >/dev/null
echo "ok: $OLD_MIGRATIONS -> $NEW_MIGRATIONS migrations, the key, datasource, schema and policy still work"

log "backup and restore of the same version, after losing the database"
backup backups/after.dump
AFTER="$(contents)"
[ "$AFTER" != "$BEFORE" ] || fail "the comparison sees no difference"
docker compose stop gateway >/dev/null 2>&1
docker compose exec -T metadata-db psql -Xq -U postgres -d querybridge_meta -c 'DROP SCHEMA qb_meta CASCADE' 2>/dev/null
restore backups/after.dump
docker compose up -d --wait 2>&1 | tail -n 1
[ "$(ready)" = 200 ] && [ "$(contents)" = "$AFTER" ] || fail "restored database differs"
[ "$(call GET /v1/datasources | json items.length)" = 2 ] || fail "datasources: $(call GET /v1/datasources)"
check_plan
echo "ok: every row equal to the backup, gateway ready"

log "runbook: block a key, delete old audit entries"
sql() { docker compose exec -T metadata-db psql -XqAt -v ON_ERROR_STOP=1 -U postgres -d querybridge_meta; }
node -e 'const fs=require("fs"),f="keys/api-keys.json",k=JSON.parse(fs.readFileSync(f));k.keys[0].disabled=process.argv[1]==="true";fs.writeFileSync(f,JSON.stringify(k))' true
docker compose restart gateway >/dev/null 2>&1; docker compose up -d --wait >/dev/null 2>&1
if call GET /v1/whoami >/dev/null 2>&1; then fail "a blocked key still works"; fi
node -e 'const fs=require("fs"),f="keys/api-keys.json",k=JSON.parse(fs.readFileSync(f));k.keys[0].disabled=process.argv[1]==="true";fs.writeFileSync(f,JSON.stringify(k))' false
docker compose restart gateway >/dev/null 2>&1; docker compose up -d --wait >/dev/null 2>&1
call GET /v1/whoami >/dev/null
sed -i 's/^QB_LOG_LEVEL=.*/QB_LOG_LEVEL=debug/' gateway.env
docker compose up -d --wait >/dev/null 2>&1
[ "$(docker inspect -f '{{range .Config.Env}}{{println .}}{{end}}' "$(docker compose ps -q gateway)" | grep -c '^QB_LOG_LEVEL=debug$')" = 1 ] || fail "a changed setting has no effect"
sql <<'SQL'
INSERT INTO qb_meta.execution_audit (at, request_id, execution_id, event, outcome, tenant_id, subject, roles, application_id, key_id, datasource_id)
SELECT now() - make_interval(years => y), 'rq', 'ex_' || repeat(y::text, 32), 'refused', 'policy_required', 'alpha_outfitters', 'operator', '{}', 'rehearsal', 'k', 'ds'
FROM (VALUES (0), (2)) v(y);
SQL
if echo 'DELETE FROM qb_meta.execution_audit' | sql 2>/dev/null; then fail "audit entries can be deleted by accident"; fi
sed -n '/^BEGIN;$/,/^COMMIT;$/p' "$WORK/new/docs/operations/runbook.md" | sql
[ "$(echo 'SELECT count(*) FROM qb_meta.execution_audit' | sql)" = 1 ] || fail "audit entries after the clean-up"
if echo 'DELETE FROM qb_meta.execution_audit' | sql 2>/dev/null; then fail "the audit trail is not protected again"; fi
echo "ok: a changed setting works after 'up'; a blocked key gets 401 after a restart; only the old audit entry is gone, and the protection is back"

log "roll back to the older version"
write_env "$OLD_IMAGE"
if docker compose up -d --wait >/dev/null 2>&1; then fail "the older version accepts the newer database"; fi
docker compose logs migrate 2>&1 | grep -q "database is newer" || fail "migrate: $(docker compose logs migrate | tail -n 3)"
echo "ok: the older version refuses the newer database"
restore backups/before.dump
docker compose up -d --wait 2>&1 | tail -n 1
[ "$(ready)" = 200 ] && [ "$(migrations)" = "$OLD_MIGRATIONS" ] || fail "not back: $(cat "$WORK/ready.json")"
[ "$(contents)" = "$BEFORE" ] || fail "contents differ from before the upgrade"
[ "$(call GET /v1/datasources | json items.length)" = 1 ] || fail "datasources: $(call GET /v1/datasources)"
check_plan
echo "ok: back on $OLD_MIGRATIONS migrations, contents equal; the datasource created after the backup is gone"

log "rehearsal.sh: PASSED"
