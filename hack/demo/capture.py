#!/usr/bin/env python3
"""Record a live `kz dashboard` session into fixtures for the static demo site.

Usage:
  kz dashboard --addr 127.0.0.1:7979 &      # against a cluster with the demo namespace
  python3 hack/demo/capture.py http://127.0.0.1:7979 shop site/demo/fixtures.json

It records real API responses before and after a real "Fix it" run, plus real
chat answers from whatever model the dashboard is configured with. Addresses
and node names are replaced with neutral ones.
"""
import json
import sys
import time
import urllib.error
import urllib.parse
import urllib.request


def call(path, body=None, method=None, raw=False):
    data = json.dumps(body).encode() if body is not None else None
    req = urllib.request.Request(BASE + path, data=data, headers=H,
                                 method=method or ("POST" if body is not None else "GET"))
    with urllib.request.urlopen(req, timeout=300) as r:
        text = r.read().decode()
    return text if raw else json.loads(text)


def strip_block(yaml_text, key):
    """Drop a top-level-ish YAML block (e.g. a node's cached `images:` list)."""
    out, skip, indent = [], False, 0
    for line in yaml_text.split("\n"):
        stripped = line.lstrip(" ")
        cur = len(line) - len(stripped)
        if skip and (cur > indent or (cur == indent and stripped.startswith("- "))):
            continue
        skip = False
        if stripped.startswith(key + ":"):
            skip, indent = True, cur
            continue
        out.append(line)
    return "\n".join(out)


def sanitize(fx):
    """Remove what a public demo should not carry: the node's image cache
    (local image names), node addresses, and the cluster CA bundle."""
    for phase in ("before", "after"):
        snap = fx.get(phase, {})
        for key in list(snap):
            if "kube-root-ca.crt" in key:
                del snap[key]
            elif key.startswith("/api/resource/yaml") and "resource=nodes" in key:
                for block in ("images", "addresses"):
                    snap[key] = strip_block(snap[key], block)
        for key in [k for k in snap if k.endswith("resource=configmaps")]:
            snap[key] = [r for r in snap[key] if r["name"] != "kube-root-ca.crt"]
    return fx


if len(sys.argv) == 3 and sys.argv[1] == "--sanitize":
    path = sys.argv[2]
    with open(path) as f:
        fixtures = sanitize(json.load(f))
    with open(path, "w") as f:
        json.dump(fixtures, f, indent=1)
    sys.exit(0)

BASE, NS, OUT = sys.argv[1], sys.argv[2], sys.argv[3]
H = {"X-KubeZilla": "1", "Content-Type": "application/json"}


def q(**kw):
    return "?" + urllib.parse.urlencode(kw)


KINDS = [  # (group, version, resource, namespaced)
    ("apps", "v1", "deployments", True), ("apps", "v1", "statefulsets", True), ("apps", "v1", "daemonsets", True),
    ("apps", "v1", "replicasets", True), ("", "v1", "pods", True), ("", "v1", "services", True),
    ("", "v1", "configmaps", True), ("networking.k8s.io", "v1", "ingresses", True),
    ("", "v1", "nodes", False), ("", "v1", "namespaces", False), ("agents.x-k8s.io", "v1beta1", "sandboxes", True),
]


def snapshot():
    s = {}
    for ep in ["overview", "pods", "agents", "findings", "events", "topology"]:
        s["/api/" + ep] = call("/api/" + ep + q(namespace=NS))
    for g, v, r, namespaced in KINDS:
        key = f"/api/resources?group={g}&version={v}&resource={r}"
        rows = call("/api/resources" + q(group=g, version=v, resource=r, namespaced=str(namespaced).lower(),
                                         namespace=NS if namespaced else ""))
        if r == "namespaces":
            rows = [x for x in rows if x["name"] in (NS, "default")]
        s[key] = rows
        for row in rows[:12]:
            yk = f"/api/resource/yaml?group={g}&version={v}&resource={r}&name={row['name']}"
            s[yk] = call("/api/resource/yaml" + q(group=g, version=v, resource=r, namespace=row.get("namespace", ""),
                                                   name=row["name"], clean="false"), raw=True)
            s[yk + "&clean=true"] = call("/api/resource/yaml" + q(group=g, version=v, resource=r,
                                                                   namespace=row.get("namespace", ""), name=row["name"],
                                                                   clean="true", reveal="true"), raw=True)
    for p in s["/api/pods"]:
        for c in p["containers"]:
            for prev in ("false", "true"):
                try:
                    s[f"/api/logs/{p['name']}/{c}/{prev}"] = call(
                        f"/api/pods/{NS}/{p['name']}/logs" + q(tail=800, container=c, previous=prev), raw=True)
                except urllib.error.HTTPError:
                    pass
    return s


def wait_for(pred, what, timeout=180):
    end = time.time() + timeout
    while time.time() < end:
        if pred():
            return
        time.sleep(3)
    sys.exit(f"timed out waiting for {what}")


def checkout_crashing():
    return any(p["name"].startswith("checkout-") and "BackOff" in p["status"] for p in call("/api/pods" + q(namespace=NS)))


out = {"config": call("/api/config"), "namespaces": [NS, "default"], "kinds": call("/api/kinds"),
       "presets": call("/api/llm/presets"), "settings": call("/api/llm/settings")}

print("waiting for checkout to be in CrashLoopBackOff…")
wait_for(checkout_crashing, "CrashLoopBackOff")
out["before"] = snapshot()

print("recording chat answers…")
pods = out["before"]["/api/pods"]
chats = {}
for p in pods:
    if p["name"].startswith("checkout-"):
        asks = ["Why are you failing?", "Summarize your last crash", "How do I fix you?", "What do your logs say?"]
    elif p["name"].startswith(("storefront-", "research-agent")):
        asks = ["What are you running?", "Are you healthy?"]
    else:
        continue
    for a in asks:
        r = call(f"/api/pods/{NS}/{p['name']}/chat", {"messages": [{"role": "user", "content": a}]})
        chats.setdefault(p["name"], {})[a] = r
        print(f"  {p['name']}: {a} ({r['latencyMs']} ms)")
    if p["name"].startswith("checkout-"):
        checkout = p["name"]
cluster = {}
for a in ["What's broken right now?", "Which pods restart the most?", "Give me a health report", "What should I fix first?"]:
    cluster[a] = call("/api/chat" + q(namespace=NS), {"messages": [{"role": "user", "content": a}]})
    print(f"  cluster: {a}")
out["chat"], out["clusterChat"] = chats, cluster
out["diagnose"] = call("/api/diagnose" + q(namespace=NS), method="POST")

print("recording a real Fix it run…")
plan = call("/api/fix/plan", {"kind": "Pod", "namespace": NS, "name": checkout})
call(f"/api/fix/{plan['id']}/apply", method="POST")
while True:
    st = call(f"/api/fix/{plan['id']}")
    if st["state"] != "running":
        break
    time.sleep(1)
out["fix"] = {"plan": plan, "final": st}
print("  →", st["state"])

wait_for(lambda: not checkout_crashing() and all(
    p["health"] == "ok" for p in call("/api/pods" + q(namespace=NS))), "healthy pods after the fix")
time.sleep(5)
out["after"] = snapshot()
out["audit"] = call("/api/audit")

text = json.dumps(sanitize(out), indent=1)
for old, new in [(out["config"].get("server", "unset"), "https://demo.kubezilla.io:6443"),
                 ("desktop-control-plane", "node-cp"), ("desktop-worker2", "node-2"), ("desktop-worker", "node-1"),
                 ("docker-desktop", "demo")]:
    text = text.replace(old, new)
with open(OUT, "w") as f:
    f.write(text)
print(f"wrote {OUT} ({len(text) // 1024} KiB)")
