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
