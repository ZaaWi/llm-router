#!/usr/bin/env python3
"""Run on the K3s server as root. Output allowlisted metadata only.

Never use kubectl templates for Secret inspection: template errors can dump
entire API objects. Subprocess output stays captured, including on failure.
"""
import argparse
import base64
import datetime
import email.utils
import json
import os
from pathlib import Path
import secrets
import sqlite3
import subprocess
import sys


def command(args, payload=None, timeout=30):
    result = subprocess.run(args, input=payload, stdout=subprocess.PIPE,
                            stderr=subprocess.PIPE, timeout=timeout)
    if result.returncode:
        raise RuntimeError("command failed; diagnostic suppressed to protect credentials")
    return result.stdout


def kube(*args, obj=None, timeout=30):
    return command(["k3s", "kubectl", *args],
                   json.dumps(obj).encode() if obj is not None else None, timeout)


def get(kind, namespace=None, name=None):
    args = ["get", kind]
    args += ["-n", namespace] if namespace else ["-A"]
    if name:
        args.append(name)
    return json.loads(kube(*args, "-o", "json"))


def report(**fields):
    print(json.dumps(fields), flush=True)


def protected_write(path, data):
    fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
    with os.fdopen(fd, "wb") as stream:
        stream.write(data)
        stream.flush()
        os.fsync(stream.fileno())


def new_backup(label):
    root = Path("/var/backups/labops-security")
    root.mkdir(mode=0o700, exist_ok=True)
    if root.is_symlink() or root.stat().st_uid != 0 or root.stat().st_mode & 0o077:
        raise RuntimeError("backup directory must be root-owned and private")
    path = root / (datetime.datetime.now(datetime.timezone.utc).strftime("%Y%m%dT%H%M%SZ")
                   + "-" + label + "-" + secrets.token_hex(4))
    path.mkdir(mode=0o700)
    return path


def audit():
    # Data is parsed only in memory; no object or exception is echoed.
    for obj in get("secrets")["items"]:
        meta = obj["metadata"]
        report(kind="Secret", namespace=meta["namespace"], name=meta["name"],
               keys=sorted(obj.get("data", {})),
               owners=[r["kind"] + "/" + r["name"] for r in meta.get("ownerReferences", [])],
               has_last_applied="kubectl.kubernetes.io/last-applied-configuration" in meta.get("annotations", {}))
    for obj in get("deployments,statefulsets,daemonsets,cronjobs")["items"]:
        meta = obj["metadata"]
        spec = obj["spec"]
        if obj["kind"] == "CronJob":
            spec = spec["jobTemplate"]["spec"]
        pod = spec["template"]["spec"]
        refs = set()
        for c in pod.get("containers", []) + pod.get("initContainers", []):
            for env in c.get("env", []):
                ref = env.get("valueFrom", {}).get("secretKeyRef")
                if ref:
                    refs.add(ref["name"] + ":" + ref["key"])
            for env in c.get("envFrom", []):
                if "secretRef" in env:
                    refs.add(env["secretRef"]["name"] + ":*")
        for volume in pod.get("volumes", []):
            if "secret" in volume:
                refs.add(volume["secret"]["secretName"] + ":volume")
        if refs:
            report(kind=obj["kind"], namespace=meta["namespace"], name=meta["name"], secret_refs=sorted(refs))


def backup():
    dest = new_backup("encrypted-recovery")
    # Online SQLite backup includes committed WAL transactions consistently.
    source = sqlite3.connect("file:/var/lib/rancher/k3s/server/db/state.db?mode=ro", uri=True)
    with sqlite3.connect(dest / "state.db") as target:
        source.backup(target)
        if target.execute("PRAGMA integrity_check").fetchone()[0] != "ok":
            raise RuntimeError("SQLite backup integrity check failed")
        rows = target.execute("SELECT value FROM kine WHERE deleted = 0 AND id IN "
                              "(SELECT MAX(id) FROM kine WHERE name LIKE '/registry/secrets/%' GROUP BY name)").fetchall()
        encrypted = sum(bytes(row[0]).startswith(b"k8s:enc:") for row in rows)
        if not rows or encrypted != len(rows):
            raise RuntimeError("current Secret rows are not all encrypted")
    source.close()
    for name, source_path in {
        "server-token": "/var/lib/rancher/k3s/server/token",
        "encryption-config.json": "/var/lib/rancher/k3s/server/cred/encryption-config.json",
        "k3s-config.yaml": "/etc/rancher/k3s/config.yaml",
    }.items():
        protected_write(dest / name, Path(source_path).read_bytes())
    os.chmod(dest / "state.db", 0o600)
    report(action="recovery-backup", path=str(dest), sqlite_integrity="ok",
           current_secret_rows=len(rows), encrypted_secret_rows=encrypted,
           includes=["database", "server-token", "encryption-config", "server-config"],
           limitation="same-host backup; off-host encrypted copy still required")


def renew_sealing_key():
    dep = get("deployment", "kube-system", "sealed-secrets-controller")
    before = get("secrets", "kube-system")["items"]
    old_names = {s["metadata"]["name"] for s in before
                 if "sealedsecrets.bitnami.com/sealed-secrets-key" in s["metadata"].get("labels", {})}
    dest = new_backup("sealing-renewal")
    protected_write(dest / "deployment.json", json.dumps(dep).encode())
    cutoff = email.utils.format_datetime(datetime.datetime.now(datetime.timezone.utc))
    container = dep["spec"]["template"]["spec"]["containers"][0]["name"]
    patch = {"metadata": {"resourceVersion": dep["metadata"]["resourceVersion"]},
             "spec": {"template": {"spec": {"containers": [{"name": container,
                       "env": [{"name": "SEALED_SECRETS_KEY_CUTOFF_TIME", "value": cutoff}]}]}}}}
    kube("patch", "deployment", "sealed-secrets-controller", "-n", "kube-system",
         "--type=strategic", "--patch-file=/dev/stdin", obj=patch)
    kube("rollout", "status", "deployment/sealed-secrets-controller", "-n", "kube-system",
         "--timeout=180s", timeout=190)
    new_names = {s["metadata"]["name"] for s in get("secrets", "kube-system")["items"]
                 if "sealedsecrets.bitnami.com/sealed-secrets-key" in s["metadata"].get("labels", {})}
    if not new_names - old_names:
        raise RuntimeError("controller healthy but no new sealing key found")
    report(action="sealing-key-renewal", new_keys=sorted(new_names-old_names),
           old_keys_retained=True, cutoff=cutoff, recovery=str(dest))


PROBE = '''
import json, os, sys, urllib.request, urllib.error
old = json.load(sys.stdin).get("old")
def call(key, path="/v1/models", body=None):
    headers = {"Content-Type": "application/json"}
    if key: headers["Authorization"] = "Bearer " + key
    req = urllib.request.Request("http://127.0.0.1:4000" + path,
        data=json.dumps(body).encode() if body else None, headers=headers)
    try:
        with urllib.request.urlopen(req, timeout=180) as response:
            data = json.load(response)
            return response.status, data
    except urllib.error.HTTPError as error:
        return error.code, {}
current = os.environ["LITELLM_MASTER_KEY"]
status, data = call(current)
result = {"current_status": status, "aliases": sorted(x["id"] for x in data.get("data", [])),
          "anonymous_status": call(None)[0]}
if old:
    result["old_status"] = call(old)[0]
    status, body = call(current, "/v1/chat/completions", {"model": "local-private",
        "messages": [{"role": "user", "content": "Reply OK."}], "max_tokens": 2})
    result["completion_status"] = status
    result["completion_has_choices"] = bool(body.get("choices"))
print(json.dumps(result))
'''


def gateway_probe(old=None):
    pods = get("pods", "gateway")["items"]
    ready = [p for p in pods if p["metadata"].get("labels", {}).get("app") == "litellm"
             and not p["metadata"].get("deletionTimestamp")
             and any(c["type"] == "Ready" and c["status"] == "True"
                     for c in p.get("status", {}).get("conditions", []))]
    if len(ready) != 1:
        raise RuntimeError("expected exactly one ready gateway")
    pod = ready[0]["metadata"]["name"]
    return json.loads(command(["k3s", "kubectl", "exec", "-i", "-n", "gateway", pod,
                               "--", "python", "-c", PROBE], json.dumps({"old": old}).encode(), 200))


def replace_master(secret, expected, value):
    kube("patch", "secret", "litellm-keys", "-n", "gateway", "--type=json",
         "--patch-file=/dev/stdin", obj=[
             {"op": "test", "path": "/metadata/resourceVersion", "value": secret["metadata"]["resourceVersion"]},
             {"op": "test", "path": "/data/LITELLM_MASTER_KEY", "value": expected},
             {"op": "replace", "path": "/data/LITELLM_MASTER_KEY", "value": value}])


def restart_gateway():
    kube("rollout", "restart", "deployment/litellm", "-n", "gateway")
    kube("rollout", "status", "deployment/litellm", "-n", "gateway", "--timeout=240s", timeout=250)


def rotate_gateway():
    secret = get("secret", "gateway", "litellm-keys")
    if secret["metadata"].get("ownerReferences"):
        raise RuntimeError("credential has a controller owner; rotate desired state instead")
    old_encoded = secret["data"]["LITELLM_MASTER_KEY"]
    old = base64.b64decode(old_encoded).decode()
    # Catch duplicated credentials before changing one copy. Values stay local.
    for item in get("secrets")["items"]:
        if item["metadata"]["uid"] == secret["metadata"]["uid"]:
            continue
        if old_encoded in item.get("data", {}).values():
            raise RuntimeError("duplicate credential found; coordinated rotation needed")
    dep = get("deployment", "gateway", "litellm")
    if dep["spec"].get("replicas") != 1:
        raise RuntimeError("unexpected gateway replica count")
    containers = dep["spec"]["template"]["spec"]["containers"]
    if len(containers) != 1:
        raise RuntimeError("unexpected gateway containers")
    env = containers[0].get("env", [])
    if containers[0].get("envFrom") or any(e["name"] == "DATABASE_URL" for e in env):
        raise RuntimeError("database-backed gateway needs separate review")
    baseline = gateway_probe()
    if baseline["current_status"] != 200 or baseline["anonymous_status"] not in (401, 403):
        raise RuntimeError("gateway authentication baseline failed")
    dest = new_backup("gateway-master")
    protected_write(dest / "secret-before.json", json.dumps(secret).encode())
    protected_write(dest / "deployment-before.json", json.dumps(dep).encode())
    new = base64.b64encode(("sk-" + secrets.token_hex(32)).encode()).decode()
    report(action="gateway-master-rotation", stage="prepared", recovery=str(dest))
    replace_master(secret, old_encoded, new)
    stage = "rollout"
    try:
        restart_gateway()
        stage = "probe"
        result = gateway_probe(old)
        report(action="gateway-verification", **result)
        if (result["current_status"] != 200 or result["old_status"] not in (401, 403)
                or result["anonymous_status"] not in (401, 403)
                or result["aliases"] != baseline["aliases"]
                or result["completion_status"] != 200 or not result["completion_has_choices"]):
            raise RuntimeError("gateway post-rotation checks failed")
        current = get("secret", "gateway", "litellm-keys")
        if current["data"].get("LITELLM_SALT_KEY") != secret["data"].get("LITELLM_SALT_KEY"):
            raise RuntimeError("salt changed during rotation")
        report(action="gateway-master-rotation", stage="verified", **result, salt_preserved=True)
    except Exception:
        # Restore only the credential we changed, with a concurrency guard.
        current = get("secret", "gateway", "litellm-keys")
        replace_master(current, new, old_encoded)
        restart_gateway()
        restored = gateway_probe()
        report(action="gateway-master-rotation", stage="rolled-back",
               failed_stage=stage,
               authentication_restored=restored["current_status"] == 200)
        raise


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("action", choices=["audit", "backup", "renew-sealing-key", "rotate-gateway", "probe-gateway"])
    args = parser.parse_args()
    if os.geteuid() != 0:
        raise RuntimeError("run as root on the K3s server")
    os.umask(0o077)
    {"audit": audit, "backup": backup, "renew-sealing-key": renew_sealing_key,
     "rotate-gateway": rotate_gateway,
     "probe-gateway": lambda: report(action="gateway-probe", **gateway_probe("sk-" + secrets.token_hex(32)))}[args.action]()


if __name__ == "__main__":
    try:
        main()
    except Exception:
        # Exceptions from parsers/HTTP/tools can contain credentials. Never
        # print repr(), stderr, response bodies, or traceback locals here.
        print("Maintenance failed; sensitive diagnostics suppressed. Check state before retrying.", file=sys.stderr)
        sys.exit(1)
