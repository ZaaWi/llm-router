# AI Control

The singleton serves authenticated JSON at `/api/v1` and `/v1`. Health and readiness probes use `/healthz` and `/readyz`. LabOps authenticates operators, requires a reason for changes and audits the operation without its payload.

## Provisioning

Run `scripts/bootstrap-ai-control-db.sh` on the k3s host for a new database. Provision the ai-control Secret with AI_CONTROL_TOKEN and an inference-only LITELLM_INFERENCE_KEY. The gateway updates that key's model scope on startup. Only LiteLLM receives its master key. Keep the internal network and database connections private.

Run `scripts/bootstrap-ai-runtime.sh` from the repository root as a cluster operator before the first sync. This creates ai-provider-keys from the existing provider keys and seeds the ai-opencode ConfigMap. It leaves existing resources alone. Rotate keys through the API. AI Control has no permission to create arbitrary Secrets or read litellm-keys. Only fingerprints and verification times persist in PostgreSQL. Native model seeds apply once. The initial native whitelist preserves big-pickle. Legacy hybrid routes stay disabled until an operator supplies an upstream.

PostgreSQL holds desired routes. Changes render litellm-config and ai-opencode, then restart the affected deployments. The service account can patch those deployments and must be protected accordingly. Re-save an alias or restart AI Control to retry failed reconciliation. Verify readiness after changes before starting tasks. LiteLLM receives the operator's explicit fallback groups for ordinary clients. Tasks use separate direct model names and perform one explicit retry in AI Control to preserve both attempts in history.

## Operations

* GET providers, GET providers/{id}/models, GET providers/openrouter/stats, POST providers/{id}/check and PUT providers/{id}/key manage access. Rotation expects a JSON key field. Model filters accept free or paid.
* GET and PUT providers/{id}/profiles list metadata and accept add, rotate, default or delete actions with a label. Supply the key only for add or rotate. The existing credential becomes Original. Select a different default and remove explicit alias references before deletion. Check and stats accept a profile query parameter. Credit balance is account-wide and usage is per key.
* GET and PUT providers/{id}/pins list and change the cloud shortlist using model and pinned. An alias with an empty key_profile follows the provider default.
* GET and POST models, PUT and DELETE models/{alias} manage routing. Approving a native model creates an enabled opencode alias. Disabling it removes the entry from the whitelist unless another enabled alias uses that upstream.
* GET context-sources lists the available snapshots. GET and POST tasks and PUT and DELETE tasks/{id} manage scheduled, event and manual tasks. DELETE disables future triggers. Use GET tasks?scope=all to include disabled tasks, POST tasks/{id}/enable to restore them and DELETE tasks/{id}/permanent to remove them while retaining completed runs. Queued or running work blocks removal. Schedules use five UTC cron fields. Chat and agent tasks accept optional `system_instructions` up to 512 characters. POST tasks/{id}/run or events/{name} queues runs. Missed minutes are skipped.
* Manual and event triggers return HTTP 202 with an array of run IDs and initial statuses, for example `[{"id":42,"status":"queued"}]`. GET runs, GET runs?summary=true and GET runs/{id} expose live status, OpenCode session and event details, and token totals. POST runs/{id}/cancel aborts queued agent work or signals an active worker to cancel. The worker closes its event stream and requests a session abort before publishing the terminal status.
* Up to four tasks run concurrently. Set OPENCODE_MAX_CONCURRENT_RUNS to limit concurrent agent runs within that total (default 1, range 1–4). A task's timeout_seconds starts when a worker claims it. Model deadlines also apply to individual attempts. Set `OPENCODE_STALL_TIMEOUT` to a positive Go duration (default `90s`) for the maximum wait for first or subsequent OpenCode progress. Startup marks queued and running rows as aborted with a restart reason and preserves the recorded progress.

Class A is restricted to direct local Ollama chat and history. B and C agents use the shared OpenCode workspace. Only attach context that may be disclosed to the selected provider and any explicit fallback. Signal delivery uses the Watchdog recipient setting via LabOps and the Signal REST API. The all setting includes the account and authorized senders. Authorized excludes the account. Custom subsets must be authorized. Signal-only runs retain metadata. Prompts, outputs and OpenCode session data are sensitive. Keep credentials out of prompts. Outputs are scrubbed before UTF-8 truncation to 32 KiB.

Run go vet and go test -race across all packages. Set AI_CONTROL_TEST_DSN to a disposable PostgreSQL database to run integration tests.
