# LLM Router

This repository owns the LiteLLM gateway, Ollama, and OpenCode. Argo CD
renders the base LiteLLM NetworkPolicy and bootstrap ConfigMap from
`gateway/litellm/`. The alternative `cloud-egress.yaml` is an
operator-managed policy with the same resource name.

Ollama uses the existing `llms/ollama-models-pvc` claim at 50 GiB.
LiteLLM keeps its `litellm` database and role. The scoped LabOps RBAC is
bundled with the gateway and OpenCode manifests. Backops owns the SQL
contract for application configuration and audit tables in `appdb`.

Runtime credentials come from the private `homelab-secrets` repository.
Public `*.example.yaml` files describe required keys. The experimental
Go proxy is archived on the local `prototype/goproxy` branch.

### OpenCode homelab MCP

Before pushing or syncing the MCP rollout, create the shared Secret in the existing `llm-router` namespace. The token is generated locally and passed to Kubernetes over stdin.

```sh
(mcp_token=$(openssl rand -hex 32) && printf '%s' "$mcp_token" | kubectl -n llm-router create secret generic mcp-readonly --from-file=MCP_READONLY_TOKEN=/dev/stdin)
```

Sync the BackOps LabOps ingress policy and use the LLM Router revision pinned by the image publishing workflow. The initial `bootstrap` image reference is replaced by that workflow. On startup, ai-control reconciles the OpenCode ConfigMap and restarts OpenCode when the generated configuration changes. If the Secret is created later or rotated, restart both `deployment/opencode` and `deployment/mcp-readonly` to reload their environment variables.

The MCP endpoint accepts authenticated JSON requests at `POST /mcp`. The service exposes `/healthz`, `/readyz`, and Prometheus text metrics at `/metrics` on port 8080 within the service's network policy.
