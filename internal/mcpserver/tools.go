package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/ajeetraina/kubezilla/internal/agent"
	"github.com/ajeetraina/kubezilla/internal/analyzer"
	"github.com/ajeetraina/kubezilla/internal/remediation"
	"github.com/ajeetraina/kubezilla/internal/sandbox"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// Log limits: enough for an agent to find the error, small enough not to
// flood its context window.
const (
	defaultTail = 200
	maxTail     = 2000
	maxLogBytes = 64 << 10
	// maxLogRead bounds what is read from the API server; only the newest
	// maxLogBytes of it are returned.
	maxLogRead   = 4 << 20
	toolDeadline = 2 * time.Minute
)

type tools struct{ d Deps }

func ptr[T any](v T) *T { return &v }

func readOnly(title string) *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{Title: title, ReadOnlyHint: true, IdempotentHint: true, DestructiveHint: ptr(false), OpenWorldHint: ptr(false)}
}

func (t *tools) register(s *mcp.Server) {
	addTool(s, &t.d, &mcp.Tool{
		Name:        "list_findings",
		Description: "Scan the cluster with KubeZilla's read-only analyzers (pods, deployments, events) and return problems, most severe first. No LLM needed.",
		Annotations: readOnly("List findings"),
	}, t.listFindings)
	addTool(s, &t.d, &mcp.Tool{
		Name:        "diagnose",
		Description: "AI root-cause analysis for one resource (Pod or Deployment): gathers its findings and asks the configured LLM for the most likely cause. Read-only.",
		Annotations: readOnly("Diagnose a resource"),
	}, t.diagnose)
	addTool(s, &t.d, &mcp.Tool{
		Name:        "pod_logs",
		Description: fmt.Sprintf("Read the tail of a pod container's logs (default %d lines, at most %d lines / %d KiB). Set previous=true for the last crashed instance.", defaultTail, maxTail, maxLogBytes>>10),
		Annotations: readOnly("Pod logs"),
	}, t.podLogs)
	addTool(s, &t.d, &mcp.Tool{
		Name:        "list_sandboxes",
		Description: "List Agent Sandbox (agents.x-k8s.io) sandboxes with readiness and isolation runtime. Reports installed=false when the CRDs are absent.",
		Annotations: readOnly("List sandboxes"),
	}, t.listSandboxes)
	addTool(s, &t.d, &mcp.Tool{
		Name: "propose_fix",
		Description: "Compile a typed, reversible remediation plan for a broken Pod or Deployment (strategy, patch, rollback, required RBAC, risk, verify). " +
			"It NEVER changes the cluster: it returns a plan ID that a human applies with `kz fix apply <planId>` within 30 minutes.",
		// Writes a local plan file, but never touches the cluster.
		Annotations: &mcp.ToolAnnotations{Title: "Propose a fix (human applies)", DestructiveHint: ptr(false), OpenWorldHint: ptr(false)},
	}, t.proposeFix)
}

// ---- list_findings ----

type ListFindingsInput struct {
	Namespace string `json:"namespace,omitempty" jsonschema:"namespace to scan; empty means all namespaces"`
}

type ListFindingsOutput struct {
	Count    int                `json:"count"`
	Findings []analyzer.Finding `json:"findings"`
	Warning  string             `json:"warning,omitempty"`
}

func (t *tools) listFindings(ctx context.Context, in ListFindingsInput) (ListFindingsOutput, error) {
	ctx, cancel := context.WithTimeout(ctx, toolDeadline)
	defer cancel()
	findings, err := observe(ctx, t.d, in.Namespace)
	out := ListFindingsOutput{Count: len(findings), Findings: findings}
	if out.Findings == nil {
		out.Findings = []analyzer.Finding{}
	}
	if err != nil {
		if len(findings) == 0 {
			return out, err
		}
		out.Warning = "some analyzers failed: " + err.Error()
	}
	return out, nil
}

func observe(ctx context.Context, d Deps, namespace string) ([]analyzer.Finding, error) {
	return agent.New(d.Typed, nil).Observe(ctx, analyzer.Scope{Namespace: namespace})
}

// ---- diagnose ----

type ResourceInput struct {
	Kind      string `json:"kind" jsonschema:"Pod or Deployment"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

func (in ResourceInput) validate() error {
	if in.Namespace == "" || in.Name == "" {
		return errors.New("namespace and name are required")
	}
	switch in.Kind {
	case "Pod", "Deployment":
		return nil
	default:
		return fmt.Errorf("kind must be Pod or Deployment, got %q", in.Kind)
	}
}

type DiagnoseOutput struct {
	Resource   string             `json:"resource"`
	Findings   []analyzer.Finding `json:"findings"`
	Summary    string             `json:"summary"`
	RootCause  string             `json:"rootCause,omitempty"`
	Confidence float64            `json:"confidence,omitempty"`
	Model      string             `json:"model,omitempty"`
}

func (t *tools) diagnose(ctx context.Context, in ResourceInput) (DiagnoseOutput, error) {
	if err := in.validate(); err != nil {
		return DiagnoseOutput{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, toolDeadline)
	defer cancel()
	all, _ := observe(ctx, t.d, in.Namespace)
	related := relatedFindings(all, in)
	out := DiagnoseOutput{Resource: in.Kind + " " + in.Namespace + "/" + in.Name, Findings: related}
	if len(related) == 0 {
		out.Findings = []analyzer.Finding{}
		out.Summary = "No problems detected for " + out.Resource + "."
		return out, nil
	}
	if t.d.NewProvider == nil {
		out.Summary = fmt.Sprintf("%d finding(s) detected. No LLM provider configured.", len(related))
		return out, nil
	}
	provider, err := t.d.NewProvider()
	if err != nil {
		out.Summary = fmt.Sprintf("%d finding(s) detected. LLM reasoning unavailable: %v", len(related), err)
		return out, nil
	}
	d := agent.New(t.d.Typed, provider).Reason(ctx, related)
	out.Summary, out.RootCause, out.Confidence, out.Model = d.Summary, d.RootCause, d.Confidence, d.Model
	return out, nil
}

// relatedFindings keeps the findings about the resource itself and, for a
// Deployment, about its ReplicaSets and pods (name-<hash>[-<suffix>]).
func relatedFindings(all []analyzer.Finding, in ResourceInput) []analyzer.Finding {
	var out []analyzer.Finding
	for _, f := range all {
		if f.Resource.Namespace != in.Namespace {
			continue
		}
		n := f.Resource.Name
		if n == in.Name || (in.Kind == "Deployment" && strings.HasPrefix(n, in.Name+"-")) {
			out = append(out, f)
		}
	}
	return out
}

// ---- pod_logs ----

type PodLogsInput struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name" jsonschema:"pod name"`
	Container string `json:"container,omitempty" jsonschema:"container name; required when the pod has more than one"`
	Tail      int64  `json:"tail,omitempty" jsonschema:"number of lines from the end (default 200, max 2000)"`
	Previous  bool   `json:"previous,omitempty" jsonschema:"logs of the previous, terminated container instance"`
}

type PodLogsOutput struct {
	Pod       string `json:"pod"`
	Container string `json:"container,omitempty"`
	Lines     int    `json:"lines"`
	Truncated bool   `json:"truncated"`
	Logs      string `json:"logs"`
}

func (t *tools) podLogs(ctx context.Context, in PodLogsInput) (PodLogsOutput, error) {
	if in.Namespace == "" || in.Name == "" {
		return PodLogsOutput{}, errors.New("namespace and name are required")
	}
	tail := in.Tail
	if tail <= 0 {
		tail = defaultTail
	}
	tail = min(tail, maxTail)
	ctx, cancel := context.WithTimeout(ctx, toolDeadline)
	defer cancel()
	opts := &corev1.PodLogOptions{Container: in.Container, TailLines: &tail, Previous: in.Previous, LimitBytes: ptr(int64(maxLogRead))}
	rc, err := t.d.Typed.CoreV1().Pods(in.Namespace).GetLogs(in.Name, opts).Stream(ctx)
	if err != nil {
		return PodLogsOutput{}, err
	}
	defer func() { _ = rc.Close() }()
	data, err := io.ReadAll(io.LimitReader(rc, maxLogRead))
	if err != nil {
		return PodLogsOutput{}, err
	}
	out := PodLogsOutput{Pod: in.Namespace + "/" + in.Name, Container: in.Container}
	if len(data) > maxLogBytes {
		// Keep the newest bytes, starting at a line boundary.
		data = data[len(data)-maxLogBytes:]
		if i := strings.IndexByte(string(data), '\n'); i >= 0 && i < len(data)-1 {
			data = data[i+1:]
		}
		out.Truncated = true
	}
	out.Logs = string(data)
	out.Lines = strings.Count(out.Logs, "\n")
	return out, nil
}

// ---- list_sandboxes ----

type ListSandboxesInput struct {
	Namespace string `json:"namespace,omitempty" jsonschema:"namespace; empty means all namespaces"`
}

type SandboxView struct {
	Namespace    string    `json:"namespace"`
	Name         string    `json:"name"`
	Created      time.Time `json:"created"`
	Ready        string    `json:"ready"`
	Reason       string    `json:"reason,omitempty"`
	Message      string    `json:"message,omitempty"`
	RuntimeClass string    `json:"runtimeClass,omitempty" jsonschema:"isolation runtime (e.g. gvisor, kata); empty means plain runc"`
}

type ListSandboxesOutput struct {
	Installed  bool          `json:"installed"`
	APIVersion string        `json:"apiVersion,omitempty"`
	Sandboxes  []SandboxView `json:"sandboxes"`
}

func (t *tools) listSandboxes(ctx context.Context, in ListSandboxesInput) (ListSandboxesOutput, error) {
	out := ListSandboxesOutput{Sandboxes: []SandboxView{}}
	if t.d.Dynamic == nil {
		return out, nil
	}
	ctx, cancel := context.WithTimeout(ctx, toolDeadline)
	defer cancel()
	v := sandbox.ServedVersion(ctx, t.d.Dynamic)
	if v == "" {
		return out, nil
	}
	out.Installed, out.APIVersion = true, "agents.x-k8s.io/"+v
	gvr := schema.GroupVersionResource{Group: "agents.x-k8s.io", Version: v, Resource: "sandboxes"}
	l, err := t.d.Dynamic.Resource(gvr).Namespace(in.Namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return out, err
	}
	for i := range l.Items {
		out.Sandboxes = append(out.Sandboxes, sandboxView(&l.Items[i]))
	}
	sort.Slice(out.Sandboxes, func(i, j int) bool {
		a, b := out.Sandboxes[i], out.Sandboxes[j]
		return a.Namespace+"/"+a.Name < b.Namespace+"/"+b.Name
	})
	return out, nil
}

func sandboxView(u *unstructured.Unstructured) SandboxView {
	v := SandboxView{Namespace: u.GetNamespace(), Name: u.GetName(), Created: u.GetCreationTimestamp().UTC(), Ready: "Unknown"}
	v.RuntimeClass, _, _ = unstructured.NestedString(u.Object, "spec", "podTemplate", "spec", "runtimeClassName")
	conds, _, _ := unstructured.NestedSlice(u.Object, "status", "conditions")
	for _, c := range conds {
		m, ok := c.(map[string]any)
		if !ok || m["type"] != "Ready" {
			continue
		}
		v.Ready, _ = m["status"].(string)
		v.Reason, _ = m["reason"].(string)
		v.Message, _ = m["message"].(string)
	}
	return v
}

// ---- propose_fix ----

// ActionView is a remediation.Action flattened for agents (and for a
// non-recursive JSON schema).
type ActionView struct {
	Type     string             `json:"type"`
	Target   remediation.Target `json:"target"`
	Patch    string             `json:"patch,omitempty"`
	Replicas *int32             `json:"replicas,omitempty"`
	RBAC     remediation.RBAC   `json:"rbac"`
	Explain  string             `json:"explain"`
	Rollback RollbackView       `json:"rollback"`
}

type RollbackView struct {
	Type    string `json:"type"`
	Patch   string `json:"patch,omitempty"`
	Explain string `json:"explain"`
}

type ProposeFixOutput struct {
	Proposed     bool                `json:"proposed"`
	PlanID       string              `json:"planId,omitempty"`
	Reason       string              `json:"reason,omitempty" jsonschema:"why no plan was proposed"`
	Strategy     string              `json:"strategy,omitempty"`
	Namespace    string              `json:"namespace"`
	Deployment   string              `json:"deployment,omitempty"`
	Summary      string              `json:"summary,omitempty"`
	RootCause    string              `json:"rootCause,omitempty"`
	Confidence   float64             `json:"confidence,omitempty"`
	Risk         string              `json:"risk,omitempty"`
	Actions      []ActionView        `json:"actions,omitempty"`
	RequiredRBAC []remediation.RBAC  `json:"requiredRBAC,omitempty" jsonschema:"the only permissions the short-lived ServiceAccount that applies the plan will hold"`
	Verify       *remediation.Verify `json:"verify,omitempty"`
	ExpiresAt    *time.Time          `json:"expiresAt,omitempty"`
	ApplyCommand string              `json:"applyCommand,omitempty" jsonschema:"the command a human runs to review and apply the plan"`
}

func (o ProposeFixOutput) planID() string { return o.PlanID }

func (t *tools) proposeFix(ctx context.Context, in ResourceInput) (ProposeFixOutput, error) {
	if err := in.validate(); err != nil {
		return ProposeFixOutput{}, err
	}
	if t.d.Plans == nil {
		return ProposeFixOutput{}, errors.New("plan store not configured")
	}
	ctx, cancel := context.WithTimeout(ctx, toolDeadline)
	defer cancel()
	out := ProposeFixOutput{Namespace: in.Namespace}
	dep, err := remediation.ResolveDeployment(ctx, t.d.Typed, in.Kind, in.Namespace, in.Name)
	if err != nil {
		out.Reason = err.Error()
		return out, nil
	}
	out.Deployment = dep
	wl, err := remediation.LoadWorkload(ctx, t.d.Typed, in.Namespace, dep)
	if err != nil {
		return out, err
	}
	plan, strategy, ok := remediation.PlanFor(wl)
	if !ok {
		out.Reason = fmt.Sprintf("No safe automatic fix matches deployment %s/%s. KubeZilla only proposes narrow, reversible fixes (probe port mismatch, image-pull rollback, OOMKilled memory bump); use diagnose and pod_logs and suggest a manual change.", in.Namespace, dep)
		return out, nil
	}
	rec, err := t.d.Plans.Save(strategy, in.Namespace, dep, "mcp", plan)
	if err != nil {
		return out, fmt.Errorf("store plan: %w", err)
	}
	out.Proposed, out.PlanID, out.Strategy = true, rec.ID, strategy
	out.Summary, out.RootCause, out.Confidence, out.Risk = plan.Summary, plan.RootCause, plan.Confidence, string(plan.Risk)
	out.Verify, out.ExpiresAt = &plan.Verify, &rec.ExpiresAt
	for _, a := range plan.Actions {
		av := ActionView{Type: string(a.Type), Target: a.Target, Patch: a.Patch, Replicas: a.Replicas, RBAC: a.RBAC, Explain: a.Explain}
		if a.Rollback != nil {
			av.Rollback = RollbackView{Type: string(a.Rollback.Type), Patch: a.Rollback.Patch, Explain: a.Rollback.Explain}
		}
		out.Actions = append(out.Actions, av)
		out.RequiredRBAC = append(out.RequiredRBAC, a.RBAC)
	}
	out.ApplyCommand = "kz fix apply " + rec.ID
	return out, nil
}
