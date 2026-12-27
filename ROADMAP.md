# KubeZilla Roadmap 🦖

KubeZilla is built in the open and aims for **CNCF Sandbox** donation. Dates are directional; community priorities steer the order.

## v0.1 — "It diagnoses" (now)
- [x] CLI scaffold (`analyze`, `diagnose`, `agent`, `version`, `demo`)
- [x] Read-only analyzers (Pod, Deployment, Event, Service, Node)
- [x] Multi-provider LLM abstraction (Claude default, OpenAI, Gemini, Ollama, Mock)
- [x] Typed `RemediationPlan` model with verify + rollback contract
- [x] Autonomy levels + policy-gate skeleton
- [x] Agent Sandbox integration interface (graceful fallback)

## Dashboard (`kz dashboard`)
- [x] Embedded web UI: Overview, Pods (+ logs), Agents (Agent Sandbox), Findings + AI diagnosis, Audit
- [ ] Route dashboard actions through typed, sandboxed remediation plans
- [ ] Docker Sandboxes (`sbx`) microVM view inside sandbox pods
- [ ] Multiple clusters via kubeconfig contexts

## v0.2 — "It acts (assisted)"
- [ ] Ephemeral scoped ServiceAccount minting
- [ ] End-to-end sandboxed apply for 5 starter strategies (probe fix, resource bump, restart, scale, image rollback)
- [ ] `kz demo` on `kind` (break → fix live)
- [ ] OPA/Rego policy engine wired in
- [ ] Audit log (structured, replayable)

## v0.3 — "Operator / GitOps"
- [ ] `Agent`, `Incident`, `RemediationPlan` CRDs + controller-runtime operator
- [ ] Helm chart + kustomize
- [ ] Prometheus/Alertmanager trigger source
- [ ] `kubectl get incidents` UX

## v0.4 — "Ecosystem"
- [ ] MCP server (drive KubeZilla from Claude Desktop / Cursor / IDEs)
- [ ] Slack / Teams approval bot
- [ ] Argo CD + Backstage integrations
- [ ] Strategy marketplace (community-contributed, signed remediation strategies)

## v0.5 — "Trustworthy autonomy"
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
