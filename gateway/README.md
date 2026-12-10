# Home-lab LLM Gateway

LiteLLM provides gateway routing, fallbacks and budgets. The bootstrap
ConfigMap in `litellm/` defines local Ollama routes using the deployment's
`OLLAMA_API_BASE`. LiteLLM stores its runtime model catalog in its own
PostgreSQL database. Backops owns the schema for `appdb.gateway_config` and
`appdb.audit_log` and applies runtime gateway settings through LabOps.

Argo CD renders the LiteLLM bootstrap and base NetworkPolicy. The private
`homelab-secrets` application provides the gateway credentials. See
[LiteLLM operations](litellm/README.md) for the configuration and credential
contracts.
