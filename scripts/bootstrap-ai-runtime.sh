#!/bin/sh
# Run once as a cluster operator. Never print Secret contents or overwrite an existing rotation.
set -eu
python3 - <<'PY'
import json, subprocess
def kube(*args, data=None):
    return subprocess.check_output(["kubectl", "-n", "llm-router", *args], input=data)

def provision(kind, name, data):
    if kube("get", kind, name, "--ignore-not-found", "-o", "name"):
        return
    doc = {"apiVersion": "v1", "kind": kind, "metadata": {"name": name}, "data": data}
    kube("create", "-f", "-", "-o", "name", data=json.dumps(doc).encode())

legacy = json.loads(kube("get", "secret", "litellm-keys", "-o", "json"))["data"]
provision("Secret", "ai-provider-keys", {k: legacy.get(k, "") for k in ("OPENROUTER_API_KEY", "NVIDIA_NIM_API_KEY")})
provision("ConfigMap", "ai-opencode", {"opencode.json": '{"enabled_providers":[]}'})
PY
