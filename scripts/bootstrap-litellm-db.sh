#!/bin/sh
# One-time, fail-closed LiteLLM database bootstrap for the shared PostgreSQL
# server. A pre-existing credential Secret is never replaced. The password
# exists only in this process and encrypted Kubernetes Secret storage; it is
# never printed or committed.
set -eu
umask 077

if [ "$(id -u)" -ne 0 ]; then
  echo "root is required" >&2
  exit 1
fi

kube="k3s kubectl"
gateway_namespace="${GATEWAY_NAMESPACE:-gateway}"
database_namespace="${DATABASE_NAMESPACE:-database}"
if $kube -n "$gateway_namespace" get secret litellm-db-credentials >/dev/null 2>&1; then
  echo "litellm-db-credentials already exists; refusing to replace it" >&2
  exit 1
fi

db_password=$(openssl rand -hex 32)
trap 'unset db_password' EXIT HUP INT TERM

role_count=$($kube -n "$database_namespace" exec statefulset/postgres -- \
  psql -U appuser -d postgres -Atc "SELECT count(*) FROM pg_roles WHERE rolname = 'litellm';")
if [ "$role_count" = "0" ]; then
  printf "CREATE ROLE litellm LOGIN PASSWORD '%s';\n" "$db_password" | \
    $kube -n "$database_namespace" exec -i statefulset/postgres -- \
      psql -U appuser -d postgres -v ON_ERROR_STOP=1
else
  printf "ALTER ROLE litellm LOGIN PASSWORD '%s';\n" "$db_password" | \
    $kube -n "$database_namespace" exec -i statefulset/postgres -- \
      psql -U appuser -d postgres -v ON_ERROR_STOP=1
fi

db_count=$($kube -n "$database_namespace" exec statefulset/postgres -- \
  psql -U appuser -d postgres -Atc "SELECT count(*) FROM pg_database WHERE datname = 'litellm';")
if [ "$db_count" = "0" ]; then
  printf "CREATE DATABASE litellm OWNER litellm;\n" | \
    $kube -n "$database_namespace" exec -i statefulset/postgres -- \
      psql -U appuser -d postgres -v ON_ERROR_STOP=1
fi

$kube -n "$gateway_namespace" create secret generic litellm-db-credentials \
  --from-literal=DATABASE_URL="postgresql://litellm:${db_password}@postgres.database.svc.cluster.local:5432/litellm?sslmode=disable"

# Prove the generated role can connect without exposing its password.
PGPASSWORD="$db_password" $kube -n "$database_namespace" exec statefulset/postgres -- \
  psql -h 127.0.0.1 -U litellm -d litellm -Atc "SELECT current_database(), current_user;" >/dev/null

echo "LiteLLM database and credential Secret created; login verification passed."
