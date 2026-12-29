# KubeZilla Roadmap 🦖

KubeZilla is built in the open and aims for **CNCF Sandbox** donation. Dates are directional; community priorities steer the order.

## v0.1 — "It diagnoses" (now)
- [x] CLI scaffold (`analyze`, `diagnose`, `agent`, `version`, `demo`)
- [x] Read-only analyzers (Pod, Deployment, Event, Service, Node)
- [x] Multi-provider LLM abstraction (Claude default, OpenAI, Gemini, Ollama, Mock)
- [x] Typed `RemediationPlan` model with verify + rollback contract
- [x] Autonomy levels + policy-gate skeleton
- [x] Agent Sandbox integration interface (graceful fallback)

## v0.2 — "It acts (assisted)"
- [x] Ephemeral scoped ServiceAccount minting (TokenRequest + per-plan Role, revoked after use)
- [ ] End-to-end apply for 5 starter strategies (~~probe fix~~ ✅, ~~memory bump~~ ✅, ~~image rollback~~ ✅, restart, scale)
- [x] `kz demo` on `kind` (break → fix live)
- [x] Policy engine wired in (`kind: Policy` — models, actions, sandboxes); OPA/Rego adapter later
- [x] Audit log (structured, hash-chained, exportable)

## v0.3 — "Control plane" (`kz dashboard`)
- [x] Embedded web UI: Overview, Pods (+ logs), Agents (Agent Sandbox), Findings + AI diagnosis, Audit
- [x] Manage: server-side apply of YAML with dry-run, templates (incl. Agent Sandbox), edit/delete any resource kind and CRDs, scale/restart workloads, create namespaces
- [x] Interactive shell into any container (xterm.js over WebSocket, exec WebSocket/SPDY)
- [x] "Talk to the pod": per-pod AI chat grounded in live spec, events and logs (secrets redacted), plus a cluster-wide assistant
- [x] Topology graph, health charts, metrics-server CPU/memory
- [x] Bring your own model from Settings: Claude, OpenAI, Gemini, Hugging Face, Ollama, Docker Model Runner, LM Studio, vLLM, any OpenAI-compatible endpoint
- [x] "Fix it": findings → typed plan → approval → scoped apply → verify with fail-fast auto-rollback
- [x] Hardened image advisor: `:latest`/undigested images, root and privilege-escalation risks, optional cosign signature checks (`kz analyze --verify-signatures`), and a Fix it that pins tags to their running digest
- [x] AI-BOM (`kz aibom` + AI inventory view): agents, model servers, MCP servers, hosted-LLM callers and GPUs, exported as CycloneDX 1.6
- [x] Port-forward to a pod or service from the dashboard (audited, closed on exit)
- [x] Workload-level logs: every pod of a Deployment/StatefulSet/DaemonSet/Job, merged and followed live
- [x] Decoded Secret editing: key/value table, per-key reveal, binary-safe, conflict-checked
- [x] Streamed chat replies (Anthropic, OpenAI-compatible, Ollama) with a Stop button
- [x] Multiple clusters via kubeconfig contexts
- [x] Helm releases, Argo CD / Flux status
- [x] In-cluster mode with OIDC login and per-user RBAC (impersonation)
- [x] Docker Sandboxes (`sbx`) microVMs on your machine, next to the cluster's sandboxes

## v0.4 — "Governed sandboxes"
- [x] Sandbox Studio: hardened Agent Sandboxes from a form — kernel isolation when available, non-root, no token, read-only root, default-deny network, auto-expiry
- [x] Docker Sandboxes (`sbx`) microVMs from the same page, with an in-browser terminal
- [x] One AI-governance policy for models (local-only), actions and sandboxes, enforced server-side
- [x] Tamper-evident audit trail: hash chain, `kz audit verify`, CloudEvents / OpenTelemetry export
- [x] Agent identity: every change stamped with plan, approver, strategy and SPIFFE ID
- [x] Sandbox templates, warm pools and claims (Agent Sandbox extensions)
- [x] Cost and idle detection per sandbox
- [ ] OPA/Rego and Kyverno policy adapters
- [ ] Per-sandbox egress allow-lists by hostname (via an egress proxy)

## v0.5 — "Operator / GitOps"
- [ ] `Agent`, `Incident`, `RemediationPlan` CRDs + controller-runtime operator
- [ ] Helm chart + kustomize
- [ ] Prometheus/Alertmanager trigger source
- [ ] `kubectl get incidents` UX

## v0.6 — "Ecosystem"
- [x] MCP server (drive KubeZilla from Claude Desktop / Cursor / IDEs) — `kz mcp`, human-approved `kz fix apply`
- [ ] Slack / Teams approval bot
- [ ] Argo CD + Backstage integrations
- [ ] Strategy marketplace (community-contributed, signed remediation strategies)

## v0.7 — "Trustworthy autonomy"
- [ ] `auto-safe` allow-list hardening + risk scoring
- [ ] Multi-cluster fleet mode
- [ ] Cost/impact estimation per plan
- [ ] Postmortem auto-drafting from the audit trail

## Ongoing
- [ ] More analyzers (community-driven — [good first issues](https://github.com/ajeetraina/kubezilla/labels/good%20first%20issue))
- [ ] More remediation strategies (each with verify + rollback)
- [ ] More LLM providers + local-model quality
- [ ] CNCF Sandbox application

Want something prioritized? Open a [feature request](https://github.com/ajeetraina/kubezilla/issues/new/choose) or +1 an existing one. 🦖
