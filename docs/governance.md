# AI governance

KubeZilla acts on clusters, so everything it does — and everything people do through it — runs under one policy and lands in one tamper-evident audit trail.

## The policy

```bash
kz policy init policy.yaml        # a commented starter
kz policy check policy.yaml       # validate it
kz dashboard --policy policy.yaml # enforce it
```

```yaml
apiVersion: kubezilla.dev/v1alpha1
kind: Policy
metadata: {name: team-default}
models:
  localOnly: false            # true: only models on this machine or a private network
  allowedProviders: []        # e.g. [anthropic, docker-model-runner, ollama]
actions:
  deny: []                    # exec, apply, delete, scale, fix, sandbox.create
  allowedStrategies: []       # limit Fix it, e.g. [probe-port-mismatch]
sandboxes:
  allowedImages: ["dhi.io/*", "docker.io/library/*"]
  requireDigest: false
  defaultTTL: 1h
  maxTTL: 8h
  maxCPU: "2"
  maxMemory: 4Gi
  networkModes: [none, web]   # none | web | open
  defaultNetwork: none
  requireKernelIsolation: false
  allowedNamespaces: []
```

Every check happens on the server. A refused request gets `403` with the rule that refused it — for example `denied by policy (sandboxes.allowedImages): ghcr.io/x/y:1 is not from an allowed registry` — and the refusal is audited. Fields you leave out keep the built-in defaults (`kz policy show` prints them). Examples: [`examples/policy`](../examples/policy).

| Rule | Applies to |
|---|---|
| `models.localOnly`, `models.allowedProviders` | Settings, chat, Diagnose, the environment's model |
| `actions.deny` | Shell, apply, delete, scale/restart/suspend, Fix it, sandbox creation |
| `actions.allowedStrategies` | Fix it |
| `sandboxes.*` | Sandbox Studio (Agent Sandbox), templates, warm pools, claims, Docker Sandboxes |

## Sandboxes

Sandbox Studio turns a short form into a hardened Agent Sandbox:

- gVisor or Kata `runtimeClassName` when the cluster has one (`requireKernelIsolation` refuses to run without)
- non-root (UID 1000), `allowPrivilegeEscalation: false`, all capabilities dropped, seccomp `RuntimeDefault`, read-only root filesystem with writable `/workspace` and `/tmp`
- no ServiceAccount token, no service links
- CPU, memory and ephemeral-storage limits
- `shutdownTime` + `shutdownPolicy: Delete` — it deletes itself; extending never goes past `maxTTL` from creation
- a NetworkPolicy owned by the sandbox: `none` blocks all traffic; `web` allows DNS and HTTP(S) to the internet but not the cluster, node networks or cloud metadata (`10/8`, `172.16/12`, `192.168/16`, `169.254/16`, `100.64/10`)

Docker Sandboxes (`sbx`) are created without a host workspace, so the agent sees no files from your machine. Each is a microVM with its own kernel; the policy bounds images and resources, and `sbx policy` governs their network.

## Attribution

Every change Fix it makes is stamped on the object:

```yaml
metadata:
  annotations:
    kubezilla.dev/plan: a96a7790f5852edc
    kubezilla.dev/strategy: image-pull-rollback
    kubezilla.dev/approved-by: alice@prod-cluster
    kubezilla.dev/identity: system:serviceaccount:shop:kz-exec-8676e0
    kubezilla.dev/spiffe-id: spiffe://cluster.local/ns/shop/sa/kz-exec-8676e0
```

The identity is the short-lived ServiceAccount minted for that one plan (revoked when it finishes); its Role, RoleBinding and ServiceAccount carry the `kubezilla.dev/plan` label. Set the SPIFFE trust domain with `kz dashboard --trust-domain`.

## The audit trail

The dashboard writes every action to `audit.jsonl` in your user config directory (`--audit-file` to move it). Each entry holds who asked (`actor`), the action, target, result (`ok`, `failed`, `denied`), the policy rule, the plan, strategy, identity and SPIFFE ID — and the SHA-256 of the entry before it.

```bash
kz audit verify                    # ✅ 42 entries, chain intact
kz audit export --format cloudevents > audit.jsonl
kz audit export --format otlp --endpoint http://otel-collector:4318/v1/logs
kz audit export --format cloudevents --endpoint https://siem.example.com/ingest --header "Authorization=Bearer $TOKEN"
```

Editing, deleting or reordering any line breaks the chain; `verify` names the line, the dashboard shows the chain as broken, and `kz dashboard` refuses to append to a broken chain until you move it aside.
