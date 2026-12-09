# LLM Router

This repository owns the LiteLLM gateway, Ollama, OpenCode, and the
experimental Go proxy. Argo CD renders the base LiteLLM NetworkPolicy and its
bootstrap ConfigMap from `gateway/litellm/`. The alternative
`cloud-egress.yaml` is an operator-managed policy with the same resource name.
Run `go test -count=1 ./...` in `gateway/goproxy` to verify the gateway
NetworkPolicy contract.

Ollama uses the existing `llms/ollama-models-pvc` claim at 50 GiB.
LiteLLM keeps its `litellm` database and role. The scoped LabOps RBAC is
bundled with the gateway and OpenCode manifests. Backops owns the SQL
contract for application configuration and audit tables in `appdb`.

Runtime credentials come from the private `homelab-secrets` repository.
Public `*.example.yaml` files describe required keys. The experimental
Go proxy is declared at zero replicas. Its dedicated gateway-namespace
credentials have example contracts for future activation.
