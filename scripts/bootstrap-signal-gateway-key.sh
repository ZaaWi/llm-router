#!/bin/sh
# Provision one least-privilege LiteLLM virtual key for the Signal bot and
# publish it to the two existing recovery/runtime Secrets. The key is never
# printed. Re-running reconciles the runtime Secret from the recovery copy and
# does not create another virtual key.
set -eu
umask 077

if [ "$(id -u)" -ne 0 ]; then
  echo "root is required" >&2
  exit 1
fi

kube="k3s kubectl"
gateway_namespace="${GATEWAY_NAMESPACE:-gateway}"
integrations_namespace="${INTEGRATIONS_NAMESPACE:-integrations}"
gateway_secret="litellm-keys"
signal_secret="signal-bot-runtime"

gateway_key=$($kube -n "$gateway_namespace" get secret "$gateway_secret" \
  -o jsonpath='{.data.SIGNAL_BOT_API_KEY}' 2>/dev/null || true)

if [ -n "$gateway_key" ]; then
  bot_key=$(printf '%s' "$gateway_key" | base64 -d)
  echo "Existing Signal virtual key found; reconciling the runtime copy."
else
  # The LiteLLM container already has its master key. Generate a restricted
  # client key through localhost so the master key never leaves that pod.
  bot_key=$($kube -n "$gateway_namespace" exec deployment/litellm -- python -c '
import json, os, urllib.request
body = json.dumps({
    "key_alias": "signal-bot",
    # Keep alias selection hot-configurable in LabOps without rotating this
    # credential. The route allowlist below still makes it inference-only.
    "models": ["all-proxy-models"],
    "allowed_routes": ["/v1/chat/completions", "/v1/models"],
    "metadata": {"managed_by": "LabOps", "client": "signal-bot"},
}).encode()
request = urllib.request.Request(
    "http://127.0.0.1:4000/key/generate",
    data=body,
    method="POST",
    headers={
        "Authorization": "Bearer " + os.environ["LITELLM_MASTER_KEY"],
        "Content-Type": "application/json",
    },
)
with urllib.request.urlopen(request, timeout=15) as response:
    key = json.load(response).get("key", "")
if not key:
    raise SystemExit("LiteLLM did not return a virtual key")
print(key, end="")
')
  if [ -z "$bot_key" ]; then
    echo "LiteLLM returned an empty virtual key" >&2
    exit 1
  fi
fi

patch_file=$(mktemp /tmp/signal-gateway-key.XXXXXX)
cleanup() {
  unset bot_key gateway_key
  rm -f "$patch_file"
}
trap cleanup EXIT HUP INT TERM

# Reconcile the key policy on every run as well as its Secret copies. This
# upgrades keys made by an older version of the script and keeps model-alias
# changes independent from credential rotation. Supplying the key on stdin
# keeps it out of the command line and process listing.
printf '%s' "$bot_key" | $kube -n "$gateway_namespace" exec -i deployment/litellm -- python -c '
import json, os, sys, urllib.request
body = json.dumps({
    "key": sys.stdin.read(),
    "models": ["all-proxy-models"],
    "allowed_routes": ["/v1/chat/completions", "/v1/models"],
    "metadata": {"managed_by": "LabOps", "client": "signal-bot"},
}).encode()
request = urllib.request.Request(
    "http://127.0.0.1:4000/key/update",
    data=body,
    method="POST",
    headers={
        "Authorization": "Bearer " + os.environ["LITELLM_MASTER_KEY"],
        "Content-Type": "application/json",
    },
)
with urllib.request.urlopen(request, timeout=15):
    pass
' >/dev/null

# `kubectl patch` merges stringData and preserves every unrelated key. The
# gateway copy is the recovery/source value LabOps uses for future reconcile;
# the integrations copy is hot-read by the running bot.
printf '{"stringData":{"SIGNAL_BOT_API_KEY":"%s"}}' "$bot_key" >"$patch_file"
$kube -n "$gateway_namespace" patch secret "$gateway_secret" --type merge \
  --patch-file "$patch_file" >/dev/null
printf '{"stringData":{"gateway-api-key":"%s"}}' "$bot_key" >"$patch_file"
$kube -n "$integrations_namespace" patch secret "$signal_secret" --type merge \
  --patch-file "$patch_file" >/dev/null

# Verify authentication with a metadata request; this is not inference and
# consumes no model tokens/request allowance.
printf '%s' "$bot_key" | $kube -n "$gateway_namespace" exec -i deployment/litellm -- python -c '
import json, sys, urllib.request
key = sys.stdin.read()
request = urllib.request.Request(
    "http://127.0.0.1:4000/v1/models",
    headers={"Authorization": "Bearer " + key},
)
with urllib.request.urlopen(request, timeout=15) as response:
    payload = json.load(response)
if not isinstance(payload.get("data"), list):
    raise SystemExit("LiteLLM model verification returned an invalid response")
' >/dev/null

echo "Signal bot virtual key is stored, synchronized, and authenticated."
