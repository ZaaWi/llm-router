# LiteLLM hybrid gateway

LiteLLM is the supported OpenAI-compatible endpoint for the lab.

Configuration has two layers, following
`../../docs/GOVERNANCE-POLICY-2026-09-16.md`:

1. **Git bootstrap** (`config.yaml`): the reviewed, versioned starting point.
   It seeds two local-only aliases and intentionally contains no cloud models.
2. **Runtime store**: LabOps keeps desired aliases and budgets in
   `gateway_config` (`appdb`) with an `audit_log` row per change. LabOps renders
   the bootstrap plus those overrides into `litellm-config`. Alias changes use
   a controlled gateway rollout; a no-op reconcile does not restart it.
3. **LiteLLM database**: LiteLLM owns the separate logical `litellm` database
   on the existing shared PostgreSQL server/PVC. Prisma migrations and reusable
   provider credentials are isolated from `appdb` and `pi_mix`; those databases
   are not moved or modified. OpenRouter rotations update the reusable
   `openrouter-labops` credential live, without a Deployment rollout. The
   gateway ingress policy permits this management path only from pods bearing
   the LabOps workload label in the `labops` namespace, on TCP port 4000.

A routine Git apply restores the bootstrap, never a cloud lane the operator
disabled.

## Milestone 1: local only

The aliases are backed by the same installed local model:

- `local-private`
- `local-fast`

The NetworkPolicy permits only DNS and `ollama.llms:11434` egress. It has no
Internet access, so these aliases cannot silently reach a cloud provider.
`local-private` must never gain a cloud route or fallback.

## Runtime secrets and database

- `litellm-keys` (in `gateway`): `LITELLM_MASTER_KEY`, `LITELLM_SALT_KEY`, the
  dedicated LiteLLM virtual key `SIGNAL_BOT_API_KEY`, and
  recovery copies of optional provider keys (`OPENROUTER_API_KEY`,
  `NVIDIA_NIM_API_KEY`). Excluded from Kustomize; never committed.
- `litellm-db-credentials` (in `gateway`): the write-only `DATABASE_URL` for the
  non-superuser `litellm` role and database. Create it once with
  `scripts/bootstrap-litellm-db.sh` from the K3s server.

LabOps uses the least-privilege `gateway` role on `appdb` for desired state and
audit. LiteLLM uses its own non-superuser role/database for Prisma-owned data.
They share one PostgreSQL instance and disk, not a schema or role.

Never commit the live Secrets or print their values. Keep `LITELLM_SALT_KEY`
stable once encrypted provider configuration is stored.

Provision the Signal bot's dedicated virtual key once from the K3s server:

```bash
sudo ../../scripts/bootstrap-signal-gateway-key.sh
```

The script is idempotent: after initial generation it reconciles the existing
recovery key into `integrations/signal-bot-runtime` and verifies authentication
without making an inference request. The key can call every configured gateway
alias so changing the Signal model in LabOps does not require key rotation, but
its route allowlist permits only chat completion and model discovery. The bot
hot-reads the runtime Secret.

## Apply and verify

```bash
kubectl apply -f 00-namespace.yaml
# Create litellm-keys out of band or through Sealed Secrets.
kubectl apply -k .
kubectl rollout status -n gateway deployment/litellm
```

Verify `/health/readiness`, authenticated `/v1/models`, and a small completion
through `local-private`. Bot behavior (model readiness/wake) is managed by the
lifecycle controller, not the gateway.

## Cloud milestone

Cloud support is enabled by applying `cloud-egress.yaml` after review. It must
include:

- sealed OpenRouter/NVIDIA credentials;
- explicit model aliases rather than mutable provider defaults where practical;
- Internet egress without access to private or cluster address ranges;
- per-client authentication and budgets;
- a documented privacy/ZDR policy;
- tested fallback behavior that never moves `local-private` traffic to cloud,
  and where fallback is *off by default* (activated per alias, class B/C only).

Cloud models are added deliberately through LabOps when a class B/C key is
present. OpenRouter keys are validated with its metadata endpoint before hot
activation; the validation does not make a model-inference request. The Git
bootstrap remains local-only.
