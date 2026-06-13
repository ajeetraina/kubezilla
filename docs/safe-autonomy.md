# Safe Autonomy — KubeZilla's Security Model 🦖

The single hardest objection to an autonomous Kubernetes agent is: **"I am not giving an LLM cluster-admin."** Correct. Neither would we. This document explains the layered controls that make it safe to let KubeZilla *act*.

## Threat model

We assume the LLM is **untrusted and potentially wrong or adversarial**:
- It may hallucinate a destructive action.
- Its output could be influenced by poisoned cluster data (e.g. a malicious pod log designed as a prompt injection).
- A bug in a remediation strategy could do the wrong thing.

The architecture is designed so that **even a fully compromised reasoning step cannot do significant damage.**

## Defense in depth

### Layer 1 — KubeZilla never holds god-mode
The agent's own identity has **read-mostly** permissions. It cannot mutate workloads directly. All mutation flows through ephemeral, scoped identities (Layer 3).

### Layer 2 — Typed plans, not shell
The model cannot emit `bash`. It can only produce a **typed `RemediationPlan`** of well-known `Action`s against well-known GVKs. Anything outside the schema is rejected before it reaches a cluster. There is no `exec`, no arbitrary `kubectl`, no `curl | sh`.

### Layer 3 — Ephemeral, least-privilege credentials
For each approved plan, KubeZilla mints a **fresh ServiceAccount** with:
- only the **verbs** the plan declared (e.g. `get,patch`),
- only on the **named resources** (e.g. `deployments/checkout` in `payments`),
- a **short token TTL** (default 5 minutes),
- destroyed immediately after execution.

A leaked or misused token is near-worthless: tiny scope, already expiring.

### Layer 4 — Kernel-isolated execution (Agent Sandbox)
The plan executes inside an [Agent Sandbox](https://agent-sandbox.sigs.k8s.io/) — **gVisor** (user-space kernel intercepting syscalls) or **Kata Containers** (hardware-virtualized, dedicated kernel per sandbox). Even if execution were hijacked, it is contained away from the host node by a real kernel boundary, not just a namespace.

### Layer 5 — Policy gate (OPA/Rego)
Before anything runs, the plan is evaluated against policy:
- allow/deny by resource kind, namespace, action type, risk score;
- **budgets**: max actions per loop, max blast radius, protected namespaces (`kube-system` is deny-by-default);
- autonomy level (see below).

### Layer 6 — Autonomy levels (human-in-the-loop dial)
| Level | Mutation behavior |
|---|---|
| `observe` | Never mutates. Diagnosis only. |
| `assisted` (default) | Requires explicit human approval before every apply. |
| `auto-safe` | Auto-applies only **allow-listed low-risk** actions; everything else needs approval. |
| `autonomous` | Full loop within the policy budget; still bounded by Layers 1–5. |

### Layer 7 — Verify + automatic rollback
Every action carries a verify predicate and a rollback. If the fix doesn't demonstrably work, KubeZilla **undoes it automatically** and escalates. Autonomy is never a one-way door.

### Layer 8 — Immutable audit trail
Every decision (signals → hypothesis → plan → policy decision → execution → verify → rollback) is recorded and replayable, satisfying change-management and forensics needs.

## What this means in practice

> An attacker who fully controls KubeZilla's LLM output, on the default `assisted` level, can at most propose a typed action that a human must approve — and which would still execute with a 5-minute, single-resource ServiceAccount inside a gVisor sandbox, and auto-roll-back if it doesn't verify.

That is a dramatically smaller attack surface than the status quo of an SRE pasting LLM-suggested `kubectl` commands into a prod terminal.

## Hardening defaults

- `kube-system` and `kubezilla-system` are protected namespaces (deny by default).
- Destructive verbs (`delete` on namespaces/PVCs/CRDs) require `autonomous` + explicit policy opt-in.
- Secrets are never sent to the LLM; analyzer output is anonymizable (à la k8sgpt) before it leaves the cluster.
- Sandbox runtime defaults to `gvisor`; `kata` is recommended for executing any model-generated code.
