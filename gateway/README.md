# Home-lab LLM Gateway (additive)

Design for integrating **free cloud LLM lanes** (OpenRouter + NVIDIA Build) into the
`k3s` cluster — **strictly additive**: nothing in `pi-mix`, `iot`, `database`,
`llms`, `opencode`, or `monitoring` is modified.

Both gateways run in their own namespace and are pinned to `vaio-server` (8 GB RAM,
456 GB disk — the Pi is too tight).

## Layout

```
litellm/        production lane — LiteLLM proxy (managed routing/fallback/budget)
goproxy/        learning lane — hand-rolled Go OpenAI-compatible proxy
database/       one-time Postgres migration for the gateway config store
```

## Lanes

- **LiteLLM** — the do-everything gateway: NVIDIA Build → OpenRouter free → local
  Ollama fallback chain, per-key budgets, Prometheus metrics. **Model catalog lives
  in Postgres at runtime** (`store_model_in_db`); the config file has no model list —
  day-2 edits go through `/model/new`, no redeploy.
- **Go proxy** — a small OpenAI-compatible proxy written from scratch, for learning
  what a gateway actually does (routing, fallbacks, streaming, caching). Runs in
  parallel, shares the same upstreams.

## Runtime config store (no hardcoded model lists in YAML)

Follows your home-lab data philosophy applied to config — but each lane uses the
store its engine supports natively:

- **goproxy (our code):** Redis is the live store it reads, Postgres is the
  durable copy, defaults are only the first-boot seed (`pi-mix:gateway:*`
  keyspace + `appdb.gateway_config`). Dual edit paths: `persist=true` (PG→Redis)
  or `persist=false` (Redis only/volatile). Admin API + `SIGHUP` reload.
- **LiteLLM (third-party):** `store_model_in_db` makes Postgres the model catalog
  natively; its own `LiteLLM_*` tables in `appdb` are auto-migrated at startup.
  Models change via `/model/new` at runtime. Redis caching is deferred until a
  Redis user with the needed commands exists (the deployed `~pi-mix:*` ACL lacks
  `INCR/DEL`). Spend-logs are off to keep writes off the vaio HDD.

```
boot:  Redis (live)  ->  miss?  ->  Postgres (durable)  ->  miss?  ->  built-in defaults (seed both)
edit:  persist=true   ->  PG upsert (durable) -> Redis SET (live) -> bump version
edit:  persist=false  ->  Redis SET (live) -> bump version      (volatile, lost on Redis restart)
```

- Admin API + `SIGHUP` reload, in-cluster only (no external surface). See
  `goproxy/README.md` for the exact calls.
- Redis key namespace `pi-mix:gateway:*` needs **no ACL change** (fits the deployed
  `~pi-mix:*` user). Concrete proof from a live test against your Redis:
  boot→defaults-seed, persist edit, SIGHUP reload, restart reads `source=redis`.
- Postgres table `gateway_config` is a **one-time manual migration** (like your
  existing ingestor migrations): `database/gateway-config-schema.yaml`.
- The `gateway` namespace carries `homelab/database-access: "true"`, which the
  existing `database` NetworkPolicies already use to admit clients.

## Verified facts (2026-09-15)

- Both `openrouter.ai/api/v1/models` and `integrate.api.nvidia.com/v1/models`
  return HTTP 200 from `vaio-server` and `the-bear` (~0.3–0.7 s, TLS OK).
- Live slugs:
  - OpenRouter free router: `openrouter/free` (23 free models on the catalog)
  - NVIDIA Build: `nvidia/nemotron-3-ultra-550b-a55b`, `nvidia/nemotron-3-super-120b-a12b`
  - Both also expose `openai/gpt-oss-20b`, `z-ai/glm-5.2:free` (OpenRouter)
- LiteLLM provider prefixes: `openrouter/<slug>` and `nvidia_nim/<slug>`
  (default NVIDIA base `https://integrate.api.nvidia.com/v1/`).
- Cluster stores: Redis `redis.database.svc.cluster.local:6379` (no persistence,
  `~pi-mix:*` ACL), Postgres `postgres.database.svc.cluster.local:5432`
  (`appdb`/`appuser`, `public` schema modifiable by `appuser`).

## Safety rules

- Cloud free models **log prompts/outputs**. Decide which data may leave the lab;
  keep personal/sensor data on the local Ollama lane.
- API keys go into **sealed-secrets** (cluster already runs sealed-secrets), never
  plaintext in manifests.
- `persist=false` config edits are deliberately fast and ephemeral — use
  `persist=true` for anything you want after a Redis restart.

## Apply order (when ready)

1. Seal the API keys + `DATABASE_URL` (see `litellm/README.md`).
2. One-time Postgres migration: apply `database/gateway-config-schema.yaml`'s
   `schema.sql` to `appdb` (for the goproxy durable leg; LiteLLM creates its own
   `LiteLLM_*` tables automatically).
3. `kubectl apply -k litellm/`  (namespace, secret refs, deploy, svc, policy)
   then run the model-seed Job (`06-model-seed-job.yaml`) to populate the catalog.
4. Smoke test through the service (curl from a pod).
5. Same for `goproxy/` (`deployment.yaml`, `service.yaml`, `networkpolicy.yaml`).

No changes to existing namespaces/workloads (labels on the *new* namespace only).
