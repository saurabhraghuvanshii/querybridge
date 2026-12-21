#!/usr/bin/env bash
# Create a local development API key (once) for the compose gateway.
#   .local/api-keys.json  hashed key file mounted into the gateway (0644, hashes only)
#   .local/dev-api-key    the plaintext token (0600) — dev use only, git-ignored
# The key may act for tenants alpha_outfitters and beta_books with all scopes. Re-running is a no-op unless --force is given.
set -euo pipefail
source "$(dirname "$0")/lib.sh"
cd "$ROOT_DIR"
require go

KEYS_FILE="${QB_API_KEYS_FILE_HOST:-.local/api-keys.json}"
TOKEN_FILE="${QB_DEV_API_KEY_FILE:-.local/dev-api-key}"
if [ "${1:-}" != "--force" ] && [ -s "$KEYS_FILE" ] && [ -s "$TOKEN_FILE" ]; then
  if grep -q '"analysis:run"' "$KEYS_FILE"; then
    echo "dev API key already exists ($TOKEN_FILE); use --force to add a new one"
    exit 0
  fi
  echo "existing dev API key predates the analysis:run scope (phase 13); adding a new key"
fi
mkdir -p "$(dirname "$KEYS_FILE")" "$(dirname "$TOKEN_FILE")"
umask 077
go run ./cmd/querybridge keygen -keys-file "$KEYS_FILE" -app dev_host \
  -tenant alpha_outfitters -tenant beta_books \
  -scope datasources:read -scope datasources:write -scope query:generate -scope query:execute -scope analysis:run \
  -scope schema:read -scope schema:write -scope policy:read -scope policy:write \
  -description "local development key" > "$TOKEN_FILE"
chmod 600 "$TOKEN_FILE"
chmod 644 "$KEYS_FILE"
echo "dev API key written to $TOKEN_FILE (hashed record in $KEYS_FILE)"
