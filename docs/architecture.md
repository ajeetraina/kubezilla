# KubeZilla Architecture 🦖

KubeZilla is an **autonomous SRE agent** for Kubernetes. Its defining principle: **the agent reasons with full context, but acts with least privilege inside a kernel-isolated sandbox.** Diagnosis is unconstrained; action is caged.

## The control loop

```
                          ┌───────────────────────────────────────────┐
                          │              KubeZilla Agent               │
                          │                                            │
   cluster signals ──────▶│  1 OBSERVE   analyzers gather facts        │
                          │  2 REASON    LLM → ranked root cause        │
                          │  3 PLAN      typed RemediationPlan          │
                          │  4 GATE      policy + autonomy decision     │
                          │  5 ACT       execute in Agent Sandbox       │
                          │  6 VERIFY    success? else ROLLBACK          │
                          │  7 LEARN     record outcome to audit log    │
                          └───────────────────────────────────────────┘
```

Each stage is a pluggable Go interface, so the community can extend any one without touching the others.

### 1. Observe — `internal/analyzer`
Read-only analyzers (Pod, Deployment, Event, Service, Node, PVC, HPA, ...) collect structured `Finding`s. This layer is intentionally close to k8sgpt's model so its analyzers and mental model port directly. Analyzers **never mutate** anything.

### 2. Reason — `internal/llm`
A provider-agnostic `Provider` interface (`Anthropic` default, plus `OpenAI`, `Gemini`, `Ollama`, and a deterministic `Mock` for tests/offline). Findings + cluster context are turned into a ranked, confidence-scored root-cause hypothesis. We constrain the model to **emit structured plans**, not free-form shell.

### 3. Plan — `internal/remediation`
The model's intent is compiled into a **typed `RemediationPlan`**: a list of `Action`s (e.g. `PatchResource`, `RestartWorkload`, `ScaleWorkload`), each carrying:
- the exact target (GVK + namespace/name + JSON patch),
- the **minimal RBAC verbs** it requires,
- a **verify** predicate (what "fixed" means),
- a **rollback** action (how to undo).

A plan with no rollback is rejected. This is the contract that makes autonomy safe and community strategies reviewable.

### 4. Gate — `internal/agent` + policy
The `Autonomy` level (`observe`/`assisted`/`auto-safe`/`autonomous`) combines with an OPA/Rego policy and a risk score to decide: **auto-apply**, **require approval**, or **refuse**. Budgets (max actions / blast radius / namespaces) are enforced here.

### 5. Act — `internal/sandbox` (the moat)
This is what makes KubeZilla different. Instead of calling the Kubernetes API with KubeZilla's own credentials, the agent:

1. **Mints an ephemeral, scoped ServiceAccount** with *only* the verbs the plan declared, on *only* the named resources, with a short token TTL.
2. **Creates an [Agent Sandbox](https://agent-sandbox.sigs.k8s.io/) `Sandbox`** (gVisor or Kata runtime) seeded with that token and the typed plan.
3. The plan executes **inside the sandbox** — kernel-isolated from the node. If the LLM ever produced something malicious or buggy, the blast radius is the sandbox + the tiny RBAC scope, not the cluster.
4. On completion the sandbox and the ServiceAccount are **torn down**; the token is invalidated.

```
  Agent ──mint──▶ ServiceAccount (verbs: patch deploy/checkout, TTL 5m)
        ──create─▶ Sandbox{runtime: gvisor, plan, token}
                      │  (gVisor/Kata — separate kernel)
                      ▼
                   kubectl/apply against API  ── scoped by SA ──▶  cluster
        ◀─teardown─ Sandbox + SA destroyed, token revoked
```

We integrate with Agent Sandbox via its CRDs (`Sandbox`, `SandboxTemplate`, `SandboxClaim`, `SandboxWarmPool`) using `unstructured` clients, so KubeZilla has **no hard module dependency** on the SIG project and degrades gracefully (falls back to a locally-isolated executor) when Agent Sandbox isn't installed.

### 6. Verify — `internal/remediation`
After acting, KubeZilla evaluates the plan's verify predicate (rollout healthy, restart count stable for N seconds, alert cleared, ...). **On failure it executes the rollback action automatically** and escalates to a human with the full trace.

### 7. Learn — audit
Every loop writes an immutable, replayable record (signals → hypothesis → plan → decision → result). This is both the compliance story and the dataset for improving strategies.

## Two ways to run it

### CLI (`cmd/kubezilla`)
The k8sgpt-style on-ramp. `analyze`, `diagnose`, `agent run`, `demo`. Uses your kubeconfig. Best for laptops, CI, and trying it in 60 seconds.

### Operator (`internal/controller`)
A controller-runtime operator reconciling first-class CRDs:
- **`Agent`** — a standing autonomous SRE scoped to namespaces, with an autonomy level, model, sandbox runtime, and policy ref.
- **`Incident`** — a detected problem with its findings and hypothesis (created by the agent, inspectable via `kubectl get incidents`).
- **`RemediationPlan`** — the typed, gated plan and its execution status.

This makes KubeZilla **GitOps-native**: declare your SRE agents in Git, review remediation as Kubernetes objects, audit via the API server.

## Package layout

```
api/v1alpha1/        CRD types: Agent, Incident, RemediationPlan
cmd/kubezilla/       cobra CLI
internal/
  agent/             the observe→…→learn control loop + autonomy gate
  analyzer/          read-only analyzers producing Findings
  llm/               provider abstraction (anthropic, openai, gemini, ollama, mock)
  remediation/       RemediationPlan, strategies, verify + rollback
  sandbox/           Agent Sandbox integration + ephemeral RBAC minting
  controller/        controller-runtime reconcilers (operator mode)
  kube/              client construction, helpers
  version/           build metadata
config/              CRDs, RBAC, samples (kustomize)
charts/kubezilla/    Helm chart
```

## Design principles

1. **Reason freely, act minimally.** The model sees everything; the executor can touch almost nothing.
2. **Typed plans over free-text shell.** Reviewable, diffable, rollback-able.
3. **No rollback, no merge.** Every remediation strategy ships its own undo.
4. **Graceful degradation.** Missing Agent Sandbox, missing metrics-server, offline LLM — KubeZilla still does something useful.
5. **Pluggable everywhere.** Analyzers, providers, strategies, policies are all interfaces — the contribution surface *is* the architecture.
