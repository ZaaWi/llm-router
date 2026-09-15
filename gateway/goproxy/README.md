# goproxy — quarantined learning lane

Status: **experimental, not deployed, and intentionally set to zero replicas**.
The supported gateway is `../litellm`. Do not enable this deployment until the
checklist under “Building & deploying” is complete.

A tiny OpenAI-compatible gateway written in Go. Its config backs onto your
existing Redis + Postgres exactly the way your telemetry pipeline does
(Redis = live/hot, Postgres = durable copy), so nothing is hardcoded in the
deployment YAML beyond bootstrap defaults.

## What it does

- `POST /v1/chat/completions` → routes by `model` to the first working upstream
- Model groups with **ordered fallback**: NVIDIA → OpenRouter → local Ollama
- `GET /v1/models` → model groups from the live config
- `GET /healthz` → liveness
- `GET/PUT /v1/admin/config` → the authenticated runtime config store
- `SIGHUP` → re-read config from Redis (picks up external edits)

## Config store (Redis + Postgres)

Boot chain and edit paths are the ones you chose:

```
boot:  Redis (live)  ->  miss?  ->  Postgres (durable)  ->  miss?  ->  built-in defaults (seed both)
edit:  persist=true   ->  PG upsert (durable) -> Redis SET (live) -> bump version
edit:  persist=false  ->  Redis SET (live) -> bump version      (volatile: lost on Redis restart)
```

- Redis key: `pi-mix:gateway:config:goproxy` (chosen to fit the existing
  `~pi-mix:*` ACL; the `pi-mix` user already has `+set +get +exists +expire`).
- Postgres row: `gateway_config(scope='goproxy')` in `appdb`. If the table is
  missing the gateway **still works** — it logs the `42P01` miss and goes live
  via Redis only. Apply the one-time migration in `database/…/gateway-config-schema.yaml`
  when you want the durable leg.
- A volatile edit (`persist=false`) is faster and intentionally lost if Redis is
  wiped; a persistent edit (recommended default) survives restarts.

### Admin usage (in-cluster only, e.g. from a pod)

```bash
# inspect current config + provenance
curl -H "Authorization: Bearer $ADMIN_KEY" <goproxy-service>:8080/v1/admin/config
#   -> {"scope":"goproxy","source":"redis|postgres|defaults","version":N,"config":{...}}

# persistent edit (PG first, then Redis)
curl -H "Authorization: Bearer $ADMIN_KEY" -X PUT <goproxy-service>:8080/v1/admin/config -d '{
  "persist": true,
  "config": {
    "routes": [
      {"name":"my-model","upstream":"https://integrate.api.nvidia.com/v1",
       "model":"nvidia/nemotron-3-ultra-550b-a55b","api_key_env":"NVIDIA_NIM_API_KEY","timeout_ms":90000}
    ]
  }
}'

# volatile edit (Redis only)
#   ... same but "persist": false ...

# reload from the store (if someone edited Redis directly)
kubectl exec deploy/goproxy -n gateway -- kill -HUP 1
```

The admin path is reachable only from approved client namespaces and always
requires `Authorization: Bearer <ADMIN_KEY>`. If `ADMIN_KEY` is unset, the
admin API fails closed with HTTP 503.

## Historical experiment notes

An earlier experiment exercised these paths against the lab Redis user (in a
dedicated key namespace, then cleaned up):
- empty Redis → PG-miss → defaults seeded into Redis
- `persist=true` edit with queued table missing → applies live, logs `42P01`
- SIGHUP reload picks up the running snapshot
- restart boots from `source=redis` with edited config intact
- degraded stores: proxy still serves requests from its in-memory snapshot

## Building & deploying

```bash
# local fast loop
GOOS=linux GOARCH=arm64 go build -o goproxy .        # arm64 for the-bear
GOPROXY baseline: go test ./...  # unit tests for boot chain, rebuild, validation

docker buildx build --platform linux/arm64,linux/amd64 -t mhmdzawi/goproxy:local . && docker push mhmdzawi/goproxy:local
kubectl apply -f deployment.yaml -f service.yaml -f networkpolicy.yaml
```

Before deployment:

1. Build and publish a reviewed image, then replace the tag with its digest.
2. Create a dedicated `goproxy-runtime/admin-key` Secret without committing it.
3. Create least-privilege, namespace-local Redis and Postgres credentials.
4. Apply the database schema and separately approve database NetworkPolicy access.
5. Add provider keys through the sealed-secret workflow, then test local-only first.
6. Server-side dry-run the manifests and review the diff before raising replicas.

The current manifest deliberately references credentials that do not exist in
the `gateway` namespace. This prevents an accidental rollout.

## The staged learning path (do these one at a time)

1. **Streaming** — relay `"stream":true` SSE without buffering
2. **Retry with backoff** — honor `Retry-After` on 429
3. **Response caching** — hash `(model, messages)` in Redis (reuses the pi-mix keyspace)
4. **Budgets / virtual keys** — token buckets per model group
5. **Prometheus metrics** — upstream status/latency counters

For each: implement it, then read how LiteLLM does the same and note the design
differences. That contrast is the point of this project.

## Honest limitations
- `persist=false` config disappears if Redis restarts (by design — it's the hot path)
- free-tier cloud models log prompts — use `local-qwen` for anything private
- request/response bodies are fully buffered until stage 1 (streaming) lands
- runtime upstreams are deliberately limited to the canonical local Ollama,
  OpenRouter, and NVIDIA endpoints; arbitrary URLs and secret environment names
  are rejected
