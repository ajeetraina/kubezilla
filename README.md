<div align="center">

# KubeZilla 🦖

**An AI SRE for Kubernetes that finds what's broken, fixes it with least-privilege, short-lived credentials, and rolls back if the fix doesn't hold — all from one `kz` binary.**

[![Release](https://img.shields.io/github/v/release/ajeetraina/kubezilla)](https://github.com/ajeetraina/kubezilla/releases/latest)
[![CI](https://github.com/ajeetraina/kubezilla/actions/workflows/ci.yaml/badge.svg)](https://github.com/ajeetraina/kubezilla/actions/workflows/ci.yaml)
[![OpenSSF Scorecard](https://api.scorecard.dev/projects/github.com/ajeetraina/kubezilla/badge)](https://scorecard.dev/viewer/?uri=github.com/ajeetraina/kubezilla)
[![Go Report Card](https://goreportcard.com/badge/github.com/ajeetraina/kubezilla)](https://goreportcard.com/report/github.com/ajeetraina/kubezilla)
[![Go Reference](https://pkg.go.dev/badge/github.com/ajeetraina/kubezilla.svg)](https://pkg.go.dev/github.com/ajeetraina/kubezilla)
[![License](https://img.shields.io/badge/license-Apache%202.0-blue.svg)](LICENSE)

**[▶ Try the live demo](https://dash.kubezilla.io)** — no install, no cluster

[Dashboard](#-the-dashboard) · [Install](#-install) · [Quickstart](#-quickstart) · [Support matrix](#-support-matrix) · [How it works](#-how-it-works) · [Roadmap](ROADMAP.md)

</div>

---

## 🖥️ The dashboard

`kz dashboard` opens a control plane for your cluster in the browser: **fix** what's broken with one reviewed click, spin up **governed AI sandboxes** on the cluster or as microVMs on your laptop, manage anything, shell into any container, and **talk to your pods** with the model of your choice — all under **one AI-governance policy** with a tamper-evident audit trail. No Electron, no login, nothing to install in the cluster — or run it in the cluster for your whole team, with sign-in and per-user RBAC. **[Try it live →](https://dash.kubezilla.io)**

<table>
  <tr>
    <td colspan="2" valign="top">
      <a href="assets/dashboard/fix-it.jpg"><img src="assets/dashboard/fix-it.jpg" alt="Fix it"></a>
      <h3>🛠 Fix it</h3>
      One click on a finding compiles a typed plan — the exact patch, its rollback and the single permission it needs. Approve it and KubeZilla applies it with a throwaway, short-lived ServiceAccount, verifies the rollout, and rolls back automatically if it doesn't hold. Today it fixes wrong probe ports, un-pullable images and OOMKilled containers, and pins mutable image tags to the exact digest already running, so what you tested is what keeps running.
    </td>
  </tr>
  <tr>
    <td width="50%" valign="top">
      <a href="assets/dashboard/sandboxes.jpg"><img src="assets/dashboard/sandboxes.jpg" alt="Sandboxes"></a>
      <h3>⬡ Sandboxes on demand</h3>
      Pick a template, set CPU, memory, network and a lifetime — get a locked-down <a href="https://agent-sandbox.sigs.k8s.io/">Agent Sandbox</a>: gVisor or Kata when available, non-root, no token, read-only root, default-deny network, auto-delete on expiry. Or start a <b>Docker Sandbox microVM</b> on your machine from the same page. Shell in, suspend, extend, see what each one costs.
    </td>
    <td width="50%" valign="top">
      <a href="assets/dashboard/governance.jpg"><img src="assets/dashboard/governance.jpg" alt="AI governance"></a>
      <h3>⛨ AI governance</h3>
      One policy file decides which models may see cluster data (local-only mode included), which actions are allowed, and what a sandbox may look like — images, lifetime, resources, network, kernel isolation. Every decision is sealed into a hash-chained audit trail you can verify and stream to your SIEM.
    </td>
  </tr>
  <tr>
    <td width="50%" valign="top">
      <a href="assets/dashboard/overview.jpg"><img src="assets/dashboard/overview.jpg" alt="Overview"></a>
      <h3>📊 Overview</h3>
      Nodes, pods, AI agents and findings at a glance, with health charts and the latest warnings.
    </td>
    <td width="50%" valign="top">
      <a href="assets/dashboard/topology.jpg"><img src="assets/dashboard/topology.jpg" alt="Topology"></a>
      <h3>🗺️ Topology</h3>
      Ingress → Service → Workload → Pod → Node as a live graph. Failing paths light up red; click any box to open it.
    </td>
  </tr>
  <tr>
    <td width="50%" valign="top">
      <a href="assets/dashboard/pod-chat.jpg"><img src="assets/dashboard/pod-chat.jpg" alt="Talk to the pod"></a>
      <h3>💬 Talk to the pod</h3>
      Ask a pod <i>"why are you failing?"</i>. The answer comes from its live spec, events and logs (secrets redacted), with the evidence quoted, and streams in as the model writes it.
    </td>
    <td width="50%" valign="top">
      <a href="assets/dashboard/terminal.jpg"><img src="assets/dashboard/terminal.jpg" alt="Terminal"></a>
      <h3>›_ Shell into any container</h3>
      A real interactive terminal in the browser, like <code>kubectl exec -it</code>, including inside AI agent sandboxes. Every session is audited.
    </td>
  </tr>
  <tr>
    <td width="50%" valign="top">
      <a href="assets/dashboard/apply-yaml.jpg"><img src="assets/dashboard/apply-yaml.jpg" alt="Create and apply YAML"></a>
      <h3>🛠️ Create & manage</h3>
      Apply YAML with a dry run first, start from templates (Deployments, Jobs, Secrets, Agent Sandboxes), edit or delete any resource kind, scale and restart workloads. Read the logs of every pod in a Deployment at once, edit Secrets as plain key/value pairs instead of base64, and port-forward to any pod or service with one click.
    </td>
    <td width="50%" valign="top">
      <a href="assets/dashboard/models.jpg"><img src="assets/dashboard/models.jpg" alt="Bring your own model"></a>
      <h3>🧠 Bring your own model</h3>
      Claude, OpenAI, Gemini, Hugging Face — or a local model with no key at all: Ollama, Docker Model Runner, LM Studio, vLLM.
    </td>
  </tr>
</table>

**Every cluster you work with.** Switch between your kubeconfig contexts from the top bar — the view re-renders against the new cluster, the switch is audited, and your kubeconfig file is never touched.

**Releases & GitOps in one place.** See every Helm release (chart, app version, status, revision history and the objects it owns) alongside Argo CD sync/health and Flux readiness, and click straight through to any resource they manage. Helm values and rendered manifests never leave the server, so secrets stay secret.

**One dashboard for the whole team.** Run it in the cluster with OIDC sign-in, and every request runs as the signed-in user through Kubernetes impersonation — your existing RBAC decides what each person can see and do, and every action is audited with who did it. The dashboard's own ServiceAccount can only impersonate; it holds no other rights.

```sh
helm install kubezilla charts/kubezilla -n kubezilla --create-namespace \
  --set dashboard.enabled=true \
  --set dashboard.oidc.issuer=https://dex.example.com \
  --set dashboard.oidc.clientID=kubezilla \
  --set dashboard.oidc.redirectURL=https://kubezilla.example.com/auth/callback \
  --set dashboard.oidc.existingSecret=kubezilla-oidc   # key: client-secret
```

Bind people the usual way (`kubectl create rolebinding … --user=alice@example.com`). Set `dashboard.oidc.groupsPrefix` (e.g. `oidc:`) to keep identity-provider groups apart from others; reserved `system:` names are never impersonated.

---

## 📦 Install

One binary, `kz`, for **macOS**, **Linux** and **Windows** on Intel/AMD (amd64) and ARM (arm64). Every installer downloads the release for your machine and verifies its SHA-256 checksum, plus its signature when `cosign` is installed.

| 🍎 [**macOS**](#-macos) | 🐧 [**Linux**](#-linux) | 🪟 [**Windows**](#-windows) |
|:---|:---|:---|
| Apple Silicon & Intel | x86_64 & arm64, any distro | x64 & ARM64, Windows 10 / 11 |
| one line in Terminal | one line in your shell | one line in PowerShell or CMD |

### 🍎 macOS

```bash
curl -fsSL https://raw.githubusercontent.com/ajeetraina/kubezilla/main/install.sh | sh
```

Installs to `/usr/local/bin` (or `~/.local/bin` if that isn't writable). Works on Apple Silicon and Intel Macs.

### 🐧 Linux

```bash
curl -fsSL https://raw.githubusercontent.com/ajeetraina/kubezilla/main/install.sh | sh
```

Same script — it detects `x86_64` or `aarch64`. Needs only `curl` and `tar`; runs on glibc and musl (Alpine) systems.

### 🪟 Windows

**PowerShell**

```powershell
irm https://raw.githubusercontent.com/ajeetraina/kubezilla/main/install.ps1 | iex
```

**CMD**

```bat
powershell -ExecutionPolicy Bypass -c "irm https://raw.githubusercontent.com/ajeetraina/kubezilla/main/install.ps1 | iex"
```

Installs `kz.exe` to `%LOCALAPPDATA%\kubezilla\bin` and adds it to your user `PATH` — no admin rights needed. Open a new terminal afterwards.

### Then check it

```bash
kz version
```

<details>
<summary>Other ways: pin a version, Go, manual download</summary>

```bash
# Pin a version or choose the install directory
curl -fsSL https://raw.githubusercontent.com/ajeetraina/kubezilla/main/install.sh | KZ_VERSION=v0.3.1 INSTALL_DIR=$HOME/bin sh
```

```powershell
$env:KZ_VERSION = "v0.3.1"; $env:INSTALL_DIR = "C:\tools\kz"
irm https://raw.githubusercontent.com/ajeetraina/kubezilla/main/install.ps1 | iex
```

```bash
# Build from source with Go 1.26+
go install github.com/ajeetraina/kubezilla/cmd/kz@latest
```

Or download the archive for your platform from the [latest release](https://github.com/ajeetraina/kubezilla/releases/latest) — `kz_<version>_<os>_<arch>.tar.gz` (`.zip` on Windows) plus `checksums.txt` — and put `kz` on your `PATH`.

</details>

### 🔏 Verify a release

Every release is signed with keyless [cosign](https://github.com/sigstore/cosign), ships an SPDX SBOM per archive, and carries GitHub build provenance. Check what you downloaded with one command:

```bash
cosign verify-blob \
  --bundle checksums.txt.sigstore.json \
  --certificate-identity-regexp '^https://github\.com/ajeetraina/kubezilla/\.github/workflows/release\.yaml@refs/tags/v' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  checksums.txt && sha256sum --ignore-missing -c checksums.txt
```

Or check the build provenance of an archive with the GitHub CLI:

```bash
gh attestation verify kz_<version>_linux_amd64.tar.gz --repo ajeetraina/kubezilla
```

More in [docs/verify.md](docs/verify.md).

## 🚀 Quickstart

![kz analyze and kz demo](assets/kz-demo.gif)

```bash
# Scan the cluster — read-only, no LLM needed
kz analyze -n shop

# Break a workload on purpose and watch KubeZilla fix it, end to end
kz demo

# Open the control plane → http://127.0.0.1:7878
kz dashboard
```

Add a model for AI root-cause analysis — hosted or local:

```bash
export ANTHROPIC_API_KEY=sk-ant-...            # Claude (default)
kz diagnose -n shop

# …or a local model, no key needed (Docker Model Runner shown)
export OPENAI_BASE_URL=http://localhost:12434/engines/v1
kz diagnose -n shop --provider openai --model ai/qwen3

# Full loop: diagnose → plan → approve → act in a sandbox → verify
kz agent run -n shop --autonomy assisted
```

| Command | What it does |
|---|---|
| `kz analyze` | Read-only scan of pods, deployments, events and image risks. No LLM needed; `--verify-signatures` adds cosign checks. |
| `kz diagnose` | AI root-cause analysis with a confidence score. Never changes anything. |
| `kz aibom` | Answers "what AI is running here?": every Agent Sandbox, model server, MCP server, hosted-LLM caller and GPU request, with evidence. Exports a CycloneDX 1.6 ML-BOM (`-o cyclonedx`). Secret values are never read. |
| `kz agent run` | The full loop, gated by an autonomy level (`observe` · `assisted` · `auto-safe` · `autonomous`). |
| `kz demo` | Deploys a broken app, then detects, diagnoses, fixes with a scoped token, verifies (auto-rollback) and cleans up. |
| `kz dashboard` | The web control plane. `--read-only` for view-only; `--policy` to govern it; `--addr` to change the port; `--context` to start on another cluster; `--in-cluster` + `--oidc-*` for a shared, signed-in dashboard. |
| `kz mcp` | Lets Claude Desktop, Cursor, VS Code or any MCP agent read findings, diagnoses and logs and propose typed fixes, without a kubeconfig of its own. Every call is audited. [Setup →](docs/mcp.md) |
| `kz fix apply <id>` | Reviews a fix an agent proposed and applies it with a short-lived, least-privilege identity, verified with auto-rollback. |
| `kz policy init` · `check` · `show` | Write, validate and print the AI-governance policy. |
| `kz audit verify` · `export` | Prove the audit trail is untouched; export it as JSONL, CloudEvents or OpenTelemetry logs, or send it to a collector. |
| `kz version` | Prints the version. |

All commands take `-n/--namespace`, `--kubeconfig`, `--provider` and `--model`.

---

## ✅ Support matrix

**Platforms**

| OS | amd64 | arm64 | Install |
|---|:---:|:---:|---|
| macOS (Apple Silicon & Intel) | ✅ | ✅ | `install.sh`, `go install`, release archive |
| Linux (glibc & musl) | ✅ | ✅ | `install.sh`, `go install`, release archive |
| Windows 10 / 11 | ✅ | ✅ | `install.ps1` (PowerShell or CMD), `go install`, release `.zip` |

**Kubernetes**

| | Support |
|---|---|
| Kubernetes versions | Built with client-go v0.36; tested on **v1.36**. Any conformant cluster should work. |
| Distributions | Tested on **kind / Docker Desktop**. Uses only standard APIs and your kubeconfig, so EKS, GKE, AKS, k3s and OpenShift are expected to work. |
| Agent Sandbox | `agents.x-k8s.io` **v1alpha1** and **v1beta1**, detected automatically; templates, warm pools and claims with the extensions. Works without it (falls back to scoped credentials, with a warning). |
| Docker Sandboxes | The [`sbx` CLI](https://docs.docker.com/ai/sandboxes/) on macOS and Linux (terminal in the browser); create/stop/remove on Windows. |
| Audit export | JSONL, CloudEvents 1.0, OpenTelemetry logs (OTLP/HTTP JSON) |
| Isolation shown | gVisor, Kata, KVM microVMs, runc (flagged as un-isolated) |
| Metrics | CPU / memory charts when [metrics-server](https://github.com/kubernetes-sigs/metrics-server) is installed |

**Models**

| Provider | Key | CLI (`--provider`, env) | Dashboard preset |
|---|:---:|---|:---:|
| Anthropic Claude (default) | ✅ | `anthropic` · `ANTHROPIC_API_KEY` | ✅ |
| OpenAI | ✅ | `openai` · `OPENAI_API_KEY` | ✅ |
| Google Gemini | ✅ | `gemini` · `GEMINI_API_KEY` | ✅ |
| Hugging Face Inference | ✅ | `openai` · `OPENAI_BASE_URL=https://router.huggingface.co/v1` + HF token | ✅ |
| Docker Model Runner | — | `openai` · `OPENAI_BASE_URL=http://localhost:12434/engines/v1` | ✅ |
| Ollama | — | `ollama` · `OLLAMA_HOST` | ✅ |
| LM Studio | — | `openai` · `OPENAI_BASE_URL=http://localhost:1234/v1` | ✅ |
| vLLM / any OpenAI-compatible server | optional | `openai` · `OPENAI_BASE_URL=…` | ✅ |

---

## 🧠 How it works

```
 observe ──▶ reason (LLM) ──▶ typed plan ──▶ policy gate ──▶ act (sandboxed) ──▶ verify
 read-only    root cause       patch + undo    autonomy level   scoped, short-lived   or auto-rollback
 analyzers    + confidence     + least RBAC    + approval       credentials
```

- **Typed plans, not shell.** The model proposes a fix; KubeZilla compiles it into a reviewable plan with its exact patch, rollback and RBAC.
- **Least privilege.** Each fix runs with a throwaway ServiceAccount that can touch only the one object it fixes, and expires in minutes.
- **No rollback, no apply.** If verification fails — or a new pod crashes, OOMs or can't pull its image — the fix is reverted automatically, usually within seconds.
- **A closed set of fixes.** Only narrow, reversible strategies are applied: probe-port mismatch, image-pull rollback and OOMKilled memory bump (capped at 4Gi). Anything else goes to a human.
- **Attributed.** Every change is stamped on the object itself — `kubezilla.dev/approved-by`, `plan`, `strategy` and the SPIFFE ID of the identity that applied it — so `kubectl get -o yaml` shows who and what changed it.
- **Governed and audited.** One [policy](docs/governance.md) bounds models, actions and sandboxes. Every decision — allowed, failed or denied — is sealed into a hash-chained audit trail; `kz audit verify` points at any line that was edited, removed or reordered.

Details: [architecture](docs/architecture.md) · [safe autonomy](docs/safe-autonomy.md)

<details>
<summary><b>Operator / GitOps (preview — controller lands in v0.4)</b></summary>

The `Agent` and `Incident` CRDs and a Helm chart are in the repo today; the in-cluster controller that reconciles them is on the [roadmap](ROADMAP.md).

```yaml
apiVersion: agents.kubezilla.dev/v1alpha1
kind: Agent
metadata:
  name: payments-sre
spec:
  scope:
    namespaces: ["payments"]
  autonomy: assisted
  model: claude-opus-5-5
  sandbox:
    runtime: gvisor          # or kata
    ttlSeconds: 300
```

</details>

---

## 🤝 Contributing

Issues and PRs are welcome — start with a [good first issue](https://github.com/ajeetraina/kubezilla/labels/good%20first%20issue) or the [v0.3 milestone](https://github.com/ajeetraina/kubezilla/milestone/1). See [CONTRIBUTING.md](CONTRIBUTING.md), the [Code of Conduct](CODE_OF_CONDUCT.md), [GOVERNANCE.md](GOVERNANCE.md) and the [AI policy](AI_POLICY.md). Report vulnerabilities privately as described in [SECURITY.md](SECURITY.md).

Apache 2.0 — see [LICENSE](LICENSE).
