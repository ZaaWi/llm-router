# OpenCode on the cluster — usage runbook

Deployment: namespace `opencode`, pod pinned to node `vaio-server` (amd64).
URLs: http://opencode.pi (traefik ingress) — add `192.168.10.140 opencode.pi` to `/etc/hosts`.
Basic auth: user `opencode`, password in secret `opencode-server` (still `change-me` placeholder).

## Talk to it (surfaces)

- **Browser / web UI**: `http://opencode.pi` — chat, pick model, review diffs.
  Note: in the UI, select `opencode / big-pickle` once per project dir if it shows a paid kilo model (v2 API default).
- **CLI → remote server** (laptop): `opencode --hostname opencode.pi` (auth via `--password`/`OPENCODE_SERVER_PASSWORD`).
- **Scripted / one-shot**: `opencode run --attach http://opencode.opencode.svc.cluster.local:4096 --dir DIR "prompt"`
  (or `--attach http://opencode.pi` with `-u/-p` from outside the cluster).
- **HTTP API** (curl):
  - classic: `POST /session` → `{id}`, `POST /session/{id}/message` `{parts:[{type:"text",text:"..."}]}`,
    read replies `GET /session/{id}/message`, stream `GET /session/{id}/event`.
    Honors config default (`opencode/big-pickle`), no key needed.
  - v2: `POST /api/session` needs explicit model on create:
    `{"model":{"providerID":"opencode","id":"big-pickle"}}` (otherwise it 401s on a paid default).
  - full spec: `http://opencode.pi/doc` (also dumped at /tmp/opencode/doc.json).

## Where the agent works (host dirs on vaio, no sudo)

| Mount         | Host path (vaio)             | Purpose                                      |
|---------------|------------------------------|----------------------------------------------|
| `/root`       | PVC `opencode-data` (local-path) | config (`/root/.config/opencode/opencode.json`), sessions DB |
| `/workspace`  | `/home/vaio/opencode-workspace` (hostPath) | default `workingDir` — put your repos/projects here |

Drop repos in with plain `git clone`/`rsync` on vaio. Files the agent creates are root-owned (container runs as root); you can read them as `vaio`, or set the pod's `runAsUser: 1000` to match.

Config: `/root/.config/opencode/opencode.json` = `{"model":"opencode/big-pickle","agent":{"build":{"model":"opencode/big-pickle"}}}` (free model, no API key).

## Scheduled briefing pipeline

CronJob `iot-report` in namespace `opencode`, hourly (`0 * * * *`). One pod runs SEVEN **sequential** stages, each an
independent `opencode run --attach` to the server (Big Pickle, `--auto`), with its own clean context and
failure isolation (a failing stage does not stop the rest). Prompts live in ConfigMap **`iot-report-prompts`** as
ordered files mounted at `/etc/iot-report/` (`01-`..`07-`):

1. `01-lab`     — lab/cluster health: nodes, real CPU/RAM%, warning events, top consumer pod per node → `Lab`, `Top`
2. `02-sensors` — `/api/status`+`/api/state`: MQTT, dht11 temp/humidity, ldr, staleness → `Sensors`
3. `03-network` — `ping` 1.1.1.1/8.8.8.8 + timed Cloudflare download + gaming verdict → `Internet`
4. `04-weather` — date/time + season/region, outdoor (wttr.in) vs room, comfort advice + a `Wisdom` line
5. `05-news`    — 3 current headlines → `News`
6. `06-summary` — reads the latest messages, posts one-line overall `Summary` starting with date/time
7. `07-history` — reads up to 100 messages, posts up to two `Insight` lines with real trend analysis

Every posted message is ONE short, complete line (~160 chars) so it renders without truncation.

**Edit a prompt:** `kubectl edit cm -n opencode iot-report-prompts` (or edit `prompts.yaml` and re-apply).
**Trigger now (from this machine):** `./vaio/start-report.sh`
**Raw trigger:** `ssh the-bear 'export KUBECONFIG=~/.kube/config && kubectl create job --from=cronjob/iot-report iot-report-now -n opencode'`
**See recent runs:** `kubectl get cronjobs,jobs,pods -n opencode`
**Change schedule:** edit `cron.yaml` `spec.schedule`, `kubectl apply -f cron.yaml`
**Change password:** `kubectl edit secret -n opencode opencode-server`, then `kubectl rollout restart -n opencode deploy/opencode`

## Gotchas

- Server binds IPv4 `0.0.0.0:4096`; inside-pod `wget localhost:...` fails because localhost→`::1` (use pod IP or the svc DNS).
- Image tag has no `v` prefix: `ghcr.io/anomalyco/opencode:1.18.30` (not `v1.18.30`).
- Ingress is host-based (`opencode.pi`); a bare cluster IP hits the catch-all `iot/dashboard-ingress`, so always use the Host header.
- Dashboard-feeding API (read target): `http://api-server.iot.svc.cluster.local:8080` — `/api/status`, `/api/state`, `/api/stream`, `/api/history?query=<valid range>`.