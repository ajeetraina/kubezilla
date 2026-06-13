<div align="center">

<img src="assets/logo.svg" alt="KubeZilla" width="170"/>

# KubeZilla 🦖

### The autonomous Kubernetes SRE you can actually trust to act — because it's caged.

**Detect → Diagnose → Plan → Remediate → Verify.** Fully autonomous. Every action runs inside a kernel-isolated [Agent Sandbox](https://agent-sandbox.sigs.k8s.io/) — never with cluster-admin on your nodes.

[![Go Report Card](https://goreportcard.com/badge/github.com/ajeetraina/kubezilla)](https://goreportcard.com/report/github.com/ajeetraina/kubezilla)
[![License](https://img.shields.io/badge/license-Apache%202.0-blue.svg)](LICENSE)
[![Go Reference](https://pkg.go.dev/badge/github.com/ajeetraina/kubezilla.svg)](https://pkg.go.dev/github.com/ajeetraina/kubezilla)
[![CI](https://github.com/ajeetraina/kubezilla/actions/workflows/ci.yaml/badge.svg)](https://github.com/ajeetraina/kubezilla/actions/workflows/ci.yaml)
[![Discord](https://img.shields.io/badge/Discord-join-5865F2?logo=discord&logoColor=white)](https://discord.gg/kubezilla)

[Quickstart](#-quickstart) · [Why KubeZilla](#-why-kubezilla) · [Architecture](docs/architecture.md) · [Safe Autonomy](docs/safe-autonomy.md) · [Roadmap](ROADMAP.md)

</div>

---

## 🦖 The 30-second pitch

[`k8sgpt`](https://github.com/k8sgpt-ai/k8sgpt) made Kubernetes troubleshooting magical — but it **only diagnoses**. It tells you what's broken; you still fix it by hand at 3am.

The obvious next step is autonomy. The reason nobody trusts an autonomous agent on their cluster is **safety**: you do *not* want an LLM holding cluster-admin, free-handing `kubectl delete` against prod.

**KubeZilla closes that gap.** It runs the full SRE loop autonomously, but every diagnostic command and every line of LLM-generated remediation executes inside a **gVisor/Kata-isolated [Agent Sandbox](https://agent-sandbox.sigs.k8s.io/)** with a **scoped, time-boxed ServiceAccount**, a **dry-run gate**, a **full audit trail**, and **automatic rollback**. The blast radius is the sandbox — not your node.

> **k8sgpt diagnoses. kagent orchestrates. KubeZilla *acts safely*.**

---

## ✨ Why KubeZilla

| | k8sgpt | kagent | **KubeZilla** |
|---|:---:|:---:|:---:|
| AI-powered diagnosis | ✅ | ✅ | ✅ |
| Autonomous remediation | ❌ | ⚠️ | ✅ |
| Kernel-isolated execution (gVisor/Kata) | ❌ | ❌ | ✅ |
| Scoped, ephemeral credentials per action | ❌ | ❌ | ✅ |
| Dry-run + human approval gates | ❌ | ⚠️ | ✅ |
| Automatic rollback on failed verify | ❌ | ❌ | ✅ |
| Full, replayable audit trail | ⚠️ | ⚠️ | ✅ |
| Multi-LLM (Claude / OpenAI / Gemini / Ollama) | ✅ | ✅ | ✅ |
| CLI **and** GitOps-native Operator | ⚠️ | ✅ | ✅ |

---

## 🚀 Quickstart

```bash
# Install
go install github.com/ajeetraina/kubezilla/cmd/kubezilla@latest

# Point at your cluster + pick a model (Claude by default)
export ANTHROPIC_API_KEY=sk-ant-...
export KUBEZILLA_MODEL=claude-opus-4-8

# 1. Diagnose — like k8sgpt, but with a remediation plan attached
kubezilla analyze

# 2. Let it propose a fix — dry-run, nothing touches the cluster yet
kubezilla diagnose --namespace payments

# 3. Full autonomous loop, sandboxed, with an approval gate before apply
kubezilla agent run --namespace payments --autonomy assisted
```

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

> Don't have a cluster? `kubezilla demo` spins up a broken workload in `kind` so you can watch KubeZilla fix it end-to-end.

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
| `observe` | Diagnose only, like k8sgpt | First day on a new cluster |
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
