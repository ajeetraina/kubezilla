<div align="center">

# KubeZilla 🦖

### The autonomous Kubernetes SRE you can actually trust to act — because it's caged.

**Detect → Diagnose → Plan → Remediate → Verify.** Fully autonomous. Every action runs inside a kernel-isolated [Agent Sandbox](https://agent-sandbox.sigs.k8s.io/) — never with cluster-admin on your nodes.

[![Release](https://img.shields.io/github/v/release/ajeetraina/kubezilla)](https://github.com/ajeetraina/kubezilla/releases/latest)
[![Go Report Card](https://goreportcard.com/badge/github.com/ajeetraina/kubezilla)](https://goreportcard.com/report/github.com/ajeetraina/kubezilla)
[![License](https://img.shields.io/badge/license-Apache%202.0-blue.svg)](LICENSE)
[![Go Reference](https://pkg.go.dev/badge/github.com/ajeetraina/kubezilla.svg)](https://pkg.go.dev/github.com/ajeetraina/kubezilla)
[![CI](https://github.com/ajeetraina/kubezilla/actions/workflows/ci.yaml/badge.svg)](https://github.com/ajeetraina/kubezilla/actions/workflows/ci.yaml)
[![Discord](https://img.shields.io/badge/Discord-join-5865F2?logo=discord&logoColor=white)](https://discord.gg/kubezilla)

[Quickstart](#-quickstart) · [What it does](#-what-kubezilla-does) · [Dashboard](#dashboard) · [Architecture](docs/architecture.md) · [Safe Autonomy](docs/safe-autonomy.md) · [Roadmap](ROADMAP.md)

</div>

---

## 🦖 Goal

Diagnosing a broken cluster is only half the job — someone still has to *fix* it, by hand, often at 3am. True autonomy means letting an agent close that loop: detect the problem, reason about the root cause, apply the fix, and confirm it worked.

The thing standing in the way is **trust**. You do *not* want an LLM holding cluster-admin, free-handing `kubectl delete` against prod.

**KubeZilla makes autonomy safe.** It runs the full SRE loop on its own, but every diagnostic command and every line of LLM-generated remediation executes inside a **gVisor/Kata-isolated [Agent Sandbox](https://agent-sandbox.sigs.k8s.io/)** with a **scoped, time-boxed ServiceAccount**, a **dry-run gate**, a **full audit trail**, and **automatic rollback**. The blast radius is the sandbox — not your node.

> **Reason freely. Act minimally. The model sees everything; the executor can touch almost nothing.**

---

## ✨ What KubeZilla does

- 🔍 **Detects & diagnoses** — read-only analyzers scan pods, deployments, events and more, then a pluggable LLM ranks the most likely root cause with a confidence score.
- 🛠️ **Remediates autonomously** — turns the diagnosis into a **typed remediation plan** (not free-text shell), then applies it and verifies the result.
- 🔒 **Acts inside a sandbox** — every action runs kernel-isolated (gVisor/Kata) with **ephemeral, least-privilege credentials** that expire in minutes. KubeZilla's own identity is read-mostly and never touches your workloads directly.
- ↩️ **Rolls back automatically** — every action ships its own undo; if the fix doesn't verify, KubeZilla reverts it and escalates. *No rollback, no apply.*
- 🎚️ **Stays in your control** — dial autonomy from "diagnose only" to "fully autonomous," with policy guardrails and human approval gates.
- 🧾 **Leaves an audit trail** — every decision (signals → hypothesis → plan → action → result) is recorded and replayable.
- 🧠 **Works with your model** — Claude (default), OpenAI, Gemini, or a local Ollama. Never locked in.
- ⚙️ **CLI _and_ GitOps-native** — a one-command CLI to start in 60 seconds, plus CRDs and an operator for declarative, in-cluster autonomy.

---

## 🚀 Quickstart

Install the `kz` CLI with Go:

```bash
go install github.com/ajeetraina/kubezilla/cmd/kz@latest
kz version
```

Or download a prebuilt binary for Linux, macOS or Windows (amd64/arm64) from the **[latest release](https://github.com/ajeetraina/kubezilla/releases/latest)**, extract it, and put `kz` on your `PATH`.

Then point it at your cluster and go:

```bash
# Point at your cluster + pick a model (Claude by default)
export ANTHROPIC_API_KEY=sk-ant-...
export KUBEZILLA_MODEL=claude-opus-4-8

# 1. Scan — a read-only diagnosis of your cluster
kz analyze

# 2. Let it propose a fix — dry-run, nothing touches the cluster yet
kz diagnose --namespace payments

# 3. Full autonomous loop, sandboxed, with an approval gate before apply
kz agent run --namespace payments --autonomy assisted

# 4. Open the dashboard: Pods + AI agents in one place
kz dashboard            # → http://127.0.0.1:7878
```

<a id="dashboard"></a>

### 🖥️ KubeZilla Dashboard

`kz dashboard` serves a web UI from the same binary — no plugins, no extra install:

- **Overview** — node, pod, agent and finding health at a glance, plus everything that needs attention.
- **Pods** — every pod with status, restarts, node and **isolation level** (runc, gVisor, Kata, KVM microVMs); click one for live logs.
- **Agents** — every [Agent Sandbox](https://agent-sandbox.sigs.k8s.io/) running an AI agent, with readiness, isolation, its pod, and warnings for privileged or un-isolated sandboxes. Claims, templates and warm pools too.
- **Findings** — KubeZilla's analyzers, with one-click **Diagnose with AI**.
- **Audit** — every action taken from the dashboard.

It uses your kubeconfig like `kubectl`, listens on `127.0.0.1:7878` by default (change it with `--addr`), and is **read-only** unless you start it with `--enable-actions` — every action is then recorded in the Audit view.

Example:

```text
🦖 KubeZilla — scanning namespace "payments"

  ● CrashLoopBackOff  payments/checkout-7f9c   (restarts: 142)
    └─ root cause: liveness probe hits :8080/health, container listens on :3000
    └─ confidence: 0.93

  Proposed remediation (sandboxed, dry-run):
    patch deployment/checkout  .spec...livenessProbe.httpGet.port  8080 → 3000

  Sandbox:  gvisor · sa/kubezilla-checkout-remediator (TTL 5m, verbs: get,patch on deployments/checkout)
  Verify:   rollout healthy AND 0 restarts in 120s, else auto-rollback

  Approve? [y/N]
```

> Don't have a cluster? `kz demo` spins up a broken workload in `kind` so you can watch KubeZilla fix it end-to-end.

---

## 🧠 How it works

```
        ┌──────────────────────────────────────────────────────────────┐
        │                        KubeZilla Agent                        │
        │   observe → reason (LLM) → plan → POLICY GATE → act → verify   │
        └───────┬───────────────────────────────┬──────────────────────┘
                │ read-only                      │ every action
                ▼                                ▼
        ┌───────────────┐                ┌──────────────────────────┐
        │  Analyzers    │                │   Agent Sandbox (SIG)    │
        │ (k8s, events, │                │  gVisor / Kata isolation │
        │  metrics)     │                │  scoped SA · TTL · audit │
        └───────────────┘                └──────────────────────────┘
```

1. **Observe** — analyzers scan resources, events, and metrics (read-only).
2. **Reason** — a pluggable LLM correlates signals into a ranked root-cause hypothesis.
3. **Plan** — KubeZilla emits a structured, typed `RemediationPlan` (not free-text shell).
4. **Policy gate** — OPA/Rego + autonomy level decide: auto-apply, require approval, or refuse.
5. **Act** — the plan executes inside an **Agent Sandbox** with a minimal, time-boxed ServiceAccount.
6. **Verify** — success criteria are checked; on failure KubeZilla **auto-rolls-back** and escalates.

Full design: **[docs/architecture.md](docs/architecture.md)** · safety model: **[docs/safe-autonomy.md](docs/safe-autonomy.md)**.

---

## 🎚️ Autonomy levels

KubeZilla never makes you choose between "useless" and "terrifying." Dial it in:

| Level | Behavior | Use it for |
|---|---|---|
| `observe` | Diagnose only — never mutates | First day on a new cluster |
| `assisted` | Propose + apply on approval (**default**) | Prod, with a human in the loop |
| `auto-safe` | Auto-apply allow-listed low-risk fixes | Restarts, probe fixes, HPA nudges |
| `autonomous` | Full loop within policy budget | Dev/staging, blue-green, on-call relief |

---

## 📦 Install (Operator / GitOps)

```bash
helm repo add kubezilla https://ajeetraina.github.io/kubezilla
helm install kubezilla kubezilla/kubezilla -n kubezilla-system --create-namespace
```

```yaml
apiVersion: agents.kubezilla.dev/v1alpha1
kind: Agent
metadata:
  name: payments-sre
spec:
  scope:
    namespaces: ["payments"]
  autonomy: assisted
  model: claude-opus-4-8
  sandbox:
    runtime: gvisor          # or kata
    ttlSeconds: 300
  policyRef: payments-guardrails
```

---

## 🗺️ Roadmap

KubeZilla is built in the open and aims for **CNCF Sandbox** donation. See **[ROADMAP.md](ROADMAP.md)**.

## 🤝 Contributing

We ❤️ contributors — good first issues are labeled and mentored. Read **[CONTRIBUTING.md](CONTRIBUTING.md)** and our **[Code of Conduct](CODE_OF_CONDUCT.md)**.

## 📄 License

Apache 2.0 — see [LICENSE](LICENSE).

<div align="center">
<sub>Built for the Kubernetes community. 🦖 Tame the chaos.</sub>
</div>
