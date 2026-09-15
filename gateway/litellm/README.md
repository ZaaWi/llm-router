# LiteLLM hybrid gateway

LiteLLM is the supported OpenAI-compatible endpoint for the lab. Configuration
is declarative in `config.yaml`; Git, not the LiteLLM admin API or PostgreSQL,
is the source of truth.

## Milestone 1: local only

The initial deployment exposes two aliases backed by the same installed local
model:

- `local-private`
- `local-fast`

The NetworkPolicy permits only DNS and `ollama.llms:11434` egress. It has no
Internet access, so these aliases cannot silently reach a cloud provider.

## Runtime secret

The `litellm-keys` Secret is deliberately excluded from Kustomize. Initially it
contains only generated `LITELLM_MASTER_KEY` and `LITELLM_SALT_KEY` values.
Provider keys are added later through a sealed-secret workflow when cloud lanes
are enabled.

Never commit the live Secret or print its values. Keep `LITELLM_SALT_KEY` stable
once encrypted provider configuration is stored.

## Apply and verify

```bash
kubectl apply -f 00-namespace.yaml
# Create litellm-keys out of band or through Sealed Secrets.
kubectl apply -k .
kubectl rollout status -n gateway deployment/litellm
```

Verify `/health/readiness`, authenticated `/v1/models`, and a small completion
through `local-private` before adding any cloud provider.

## Cloud milestone

Cloud support is a separate reviewed change. It must include:

- sealed OpenRouter/NVIDIA credentials;
- explicit model aliases rather than mutable provider defaults where practical;
- Internet egress without access to private or cluster address ranges;
- per-client authentication and budgets;
- a documented privacy/ZDR policy;
- tested fallback behavior that never moves `local-private` traffic to cloud.

The old database/seed experiment remains in the repository for reference but is
not part of the Kustomization.
