# ai-control

The service listens on `ai-control.llm-router.svc.cluster.local:8080`.
Only trusted backops callers should hold its bearer token. The token can
launch OpenCode sessions with the existing bot's permissions. Use an encrypted
cluster network for internal HTTP and PostgreSQL traffic.

## Deployment

* Run `scripts/bootstrap-ai-control-db.sh` as root on the k3s host when
  provisioning the database. It creates or reuses `ai-control-db-credentials`
  in `llm-router` and verifies login. It assumes the same PostgreSQL network
  and TLS settings as the gateway. Check database-side ingress from ai-control.
* Provision the `ai-control` Secret separately with a random
  `AI_CONTROL_TOKEN` (at least 32 bytes) and `LITELLM_INFERENCE_KEY`.
  Issue a virtual key restricted to inference and the four approved aliases.
  Scope is enforced by LiteLLM. The service cannot infer it from a key string.
  The deployment reads the existing `opencode-server` credentials.
* The gateway bootstrap contains only local routes. Configure both hybrid
  routes through the existing gateway management process before using them.
  The admin client is separate from the runtime and has no API route.
* Set `OPENCODE_FREE_MODELS` to a comma-separated list of reviewed native
  IDs ending in `-free`. Empty disables native models. Fetch
  `GET /v1/opencode.json` with authentication and use it for the existing
  `opencode-config` Secret's `opencode.json` entry through private provisioning.
  Restart OpenCode after config or key changes. The generator only emits an
  environment reference. ai-control has no Kubernetes credentials.
* Keep a single replica with Recreate. Up to four runs execute concurrently.
  Pending runs survive restart. Startup marks abandoned running jobs
  interrupted to avoid repeating agent side effects. Cron uses five fields
  in UTC and deduplicates each scheduled minute. Missed minutes are skipped.

## API

GET /healthz checks process health. GET /readyz checks database access and
the four approved aliases. Both probes are unauthenticated.
All `/v1/` routes also accept the `/api/v1/` prefix. All other calls require the Authorization bearer header. Send JSON to
`POST /v1/tasks` to create a task and receive its numeric ID.

```json
{
  "name": "local-check",
  "runner": "chat",
  "class": "A",
  "model": "local-private",
  "prompt": "Respond with a short greeting.",
  "timeout_seconds": 60,
  "cron": "0 8 * * *",
  "event": "daily-check"
}
```

Cron and event are optional. Timeouts range from 1 to 900 seconds.
Class A permits only local-private and local-fast chat, sent directly to
Ollama using the bootstrap model. Classes B and C also permit hybrid-general
and hybrid-general--fallback through LiteLLM and the agent runner through
OpenCode. Native models use `opencode/<id>` and require the agent runner.
The shared OpenCode server has cloud access.

| Request | Effect |
| --- | --- |
| GET /api/v1/models or /v1/models | List aliases and allowed native IDs |
| GET /v1/tasks | List enabled task metadata |
| DELETE /v1/tasks/{id} | Disable future triggers, leaving existing runs intact |
| POST /v1/tasks/{id}/run | Queue a manual run and return its ID in an array |
| POST /v1/events/{name} | Queue matching tasks and return run IDs |
| GET /v1/runs | Latest 100 runs |
| GET /v1/runs/{id} | Status, timestamps, duration_ms, model_used, output_text and error_text |
| POST /v1/runs/{id}/cancel | Cancel queued or active work and attempt upstream abort |
| GET /v1/opencode/health | Check authenticated server health |
| POST /v1/providers/{provider}/validate | Validate a JSON key field against openrouter or nvidia |

Prompts persist in PostgreSQL. Keep credentials out of prompts. Both run endpoints include nullable results. Use
`?summary=true` on the list to omit output during polling. Chat results use
the returned model ID when available, otherwise the requested route. Output
is capped at 16 KiB with best-effort credential redaction. Treat results as
sensitive. Errors never include raw provider responses. OpenCode maintains
its own session data. Provider validation checks endpoint access only.

## Tests

Run `go test ./...`, `go test -race ./...` and `go vet ./...` here.
Set `AI_CONTROL_TEST_DSN` to a disposable PostgreSQL database to include
the scheduler integration test. It creates and drops its own schema.
