#!/bin/sh
# Run on the k3s host. Keep credentials out of argv, traces and SQL logs.
set +x
set -eu
umask 077
[ "$(id -u)" -eq 0 ] || { echo "root is required" >&2; exit 1; }
ns=llm-router
secret=ai-control-db-credentials
prefix='postgresql://ai_control:'
suffix='@postgres.database.svc.cluster.local:5432/ai_control?sslmode=disable'

fail() { echo "$1" >&2; exit 1; }
admin() {
  k3s kubectl -n database exec -i statefulset/postgres -- \
    psql -XqAt -U appuser -d postgres -v ON_ERROR_STOP=1 "$@"
}
trap 'unset password url encoded' EXIT
present=$(k3s kubectl -n "$ns" get secret "$secret" --ignore-not-found -o name)
role=$(admin -c "SELECT count(*) FROM pg_roles WHERE rolname='ai_control'")
if [ -z "$present" ]; then
  [ "$role" = 0 ] || fail "Existing role without Secret. Refusing to rotate."
  password=$(openssl rand -hex 32)
  printf '%s%s%s' "$prefix" "$password" "$suffix" |
    k3s kubectl -n "$ns" create secret generic "$secret" --from-file=DATABASE_URL=/dev/stdin >/dev/null 2>&1 ||
    fail "Secret creation failed"
else
  encoded=$(k3s kubectl -n "$ns" get secret "$secret" -o jsonpath='{.data.DATABASE_URL}')
  url=$(printf '%s' "$encoded" | base64 -d)
  password=${url#"$prefix"}
  password=${password%"$suffix"}
  [ "$url" = "$prefix$password$suffix" ] || fail "Unexpected database URL"
fi
case "$password" in *[!0-9a-f]*) fail "Unexpected credential format";; esac
[ "${#password}" = 64 ] || fail "Unexpected credential length"

if [ "$role" = 0 ]; then
  # psql hashes the password client-side. Keep creation atomic on failure.
  printf '%s\n%s\n' "$password" "$password" |
    admin -1 -c 'CREATE ROLE ai_control LOGIN' -c '\password ai_control' >/dev/null 2>&1 || fail "Role creation failed"
fi
owner=$(admin -c "SELECT pg_get_userbyid(datdba) FROM pg_database WHERE datname='ai_control'")
case "$owner" in
  '') admin -c 'CREATE DATABASE ai_control OWNER ai_control' ;;
  ai_control) ;;
  *) fail "Database belongs to another role" ;;
esac
printf '%s\n' "$password" | k3s kubectl -n database exec -i statefulset/postgres -- \
  sh -ec 'read -r PGPASSWORD; export PGPASSWORD; exec psql -Xw -h 127.0.0.1 -U ai_control -d ai_control -c "SELECT 1"' \
  >/dev/null 2>&1 || fail "Login verification failed. Existing credentials were preserved."
echo "ai_control database and login verified."
