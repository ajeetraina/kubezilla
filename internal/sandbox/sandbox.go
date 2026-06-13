// Package sandbox is KubeZilla's moat: it runs remediation *inside* a
// kernel-isolated Agent Sandbox (https://agent-sandbox.sigs.k8s.io), seeded
// with an ephemeral, least-privilege ServiceAccount token, instead of acting
// with KubeZilla's own credentials against the host node.
//
// It integrates with Agent Sandbox via its CRDs using the dynamic client, so
// KubeZilla has no hard module dependency on the SIG project and degrades
// gracefully (LocalExecutor) when Agent Sandbox is not installed.
package sandbox

import (
	"context"
	"fmt"

	"github.com/ajeetraina/kubezilla/internal/remediation"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
)

// Runtime selects the isolation backend.
type Runtime string

const (
	RuntimeGVisor Runtime = "gvisor"
	RuntimeKata   Runtime = "kata"
)

// Config configures how a sandbox is created.
type Config struct {
	Runtime    Runtime
	TTLSeconds int
	// Image is the executor image run inside the sandbox. It receives the typed
	// plan and the scoped token and applies the plan against the API server.
	Image string
	// Namespace is where the Sandbox object and ephemeral RBAC are created.
	Namespace string
}

// DefaultConfig returns safe defaults: gVisor isolation, 5-minute TTL.
func DefaultConfig() Config {
	return Config{
		Runtime:    RuntimeGVisor,
		TTLSeconds: 300,
		Image:      "ghcr.io/ajeetraina/kubezilla-executor:latest",
		Namespace:  "kubezilla-system",
	}
}

// sandboxGVR is the Agent Sandbox custom resource. The group/version is
// overridable because the SIG API is still stabilizing; this default matches
// the kubernetes-sigs/agent-sandbox convention.
var sandboxGVR = schema.GroupVersionResource{
	Group:    "agents.x-k8s.io",
	Version:  "v1alpha1",
	Resource: "sandboxes",
}

// Result reports the outcome of a sandboxed execution.
type Result struct {
	SandboxName string
	Isolated    bool // true when a real Agent Sandbox provided kernel isolation
	Runtime     string
	Message     string
}

// Executor applies a validated plan. Implementations differ only in *where* the
// plan runs; the safety contract (scoped RBAC, verify, rollback) is identical.
type Executor interface {
	Execute(ctx context.Context, plan *remediation.Plan, token string) (*Result, error)
}

// Available reports whether the Agent Sandbox CRD is served by the cluster.
func Available(ctx context.Context, dyn dynamic.Interface) bool {
	_, err := dyn.Resource(sandboxGVR).Namespace("").List(ctx, listOneOpts())
	return err == nil
}

// NewExecutor returns the strongest available executor: a real Agent Sandbox
// when the CRD is present, otherwise the LocalExecutor with a clear warning.
func NewExecutor(ctx context.Context, dyn dynamic.Interface, cfg Config) Executor {
	if Available(ctx, dyn) {
		return &SandboxExecutor{dyn: dyn, cfg: cfg}
	}
	return &LocalExecutor{cfg: cfg}
}

// SandboxExecutor runs the plan inside an Agent Sandbox custom resource.
type SandboxExecutor struct {
	dyn dynamic.Interface
	cfg Config
}

// Execute creates a Sandbox object that carries the plan and the scoped token.
// The Agent Sandbox controller schedules a gVisor/Kata-isolated pod that runs
// the executor image; on completion the sandbox (and the ephemeral SA minted by
// the caller) are torn down.
func (e *SandboxExecutor) Execute(ctx context.Context, plan *remediation.Plan, token string) (*Result, error) {
	if err := plan.Validate(); err != nil {
		return nil, fmt.Errorf("refusing to execute invalid plan: %w", err)
	}
	obj := e.buildSandbox(plan, token)
	created, err := e.dyn.Resource(sandboxGVR).Namespace(e.cfg.Namespace).Create(ctx, obj, createOpts())
	if err != nil {
		return nil, fmt.Errorf("create Sandbox: %w", err)
	}
	return &Result{
		SandboxName: created.GetName(),
		Isolated:    true,
		Runtime:     string(e.cfg.Runtime),
		Message:     fmt.Sprintf("plan executing in %s-isolated Agent Sandbox %q", e.cfg.Runtime, created.GetName()),
	}, nil
}

// buildSandbox renders the Agent Sandbox custom resource for a plan.
func (e *SandboxExecutor) buildSandbox(plan *remediation.Plan, token string) *unstructured.Unstructured {
	name := fmt.Sprintf("kz-remediation-%s", shortHash(plan.Summary))
	return &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": sandboxGVR.Group + "/" + sandboxGVR.Version,
		"kind":       "Sandbox",
		"metadata": map[string]interface{}{
			"name":      name,
			"namespace": e.cfg.Namespace,
			"labels": map[string]interface{}{
				"app.kubernetes.io/managed-by": "kubezilla",
				"kubezilla.dev/purpose":        "remediation",
			},
		},
		"spec": map[string]interface{}{
			"runtime":    string(e.cfg.Runtime),
			"ttlSeconds": int64(e.cfg.TTLSeconds),
			"container": map[string]interface{}{
				"image": e.cfg.Image,
				"env": []interface{}{
					map[string]interface{}{"name": "KUBEZILLA_PLAN_SUMMARY", "value": plan.Summary},
					// The scoped, short-TTL token is the only credential the
					// sandbox ever sees — never KubeZilla's own.
					map[string]interface{}{"name": "KUBEZILLA_SCOPED_TOKEN", "value": token},
				},
			},
		},
	}}
}

// LocalExecutor is the graceful-degradation fallback when Agent Sandbox is not
// installed. It still honors the scoped-token + validated-plan contract, but
// cannot provide kernel isolation, so it warns loudly.
type LocalExecutor struct {
	cfg Config
}

func (e *LocalExecutor) Execute(_ context.Context, plan *remediation.Plan, _ string) (*Result, error) {
	if err := plan.Validate(); err != nil {
		return nil, fmt.Errorf("refusing to execute invalid plan: %w", err)
	}
	return &Result{
		Isolated: false,
		Runtime:  "none",
		Message:  "Agent Sandbox CRD not found — would run with scoped RBAC but WITHOUT kernel isolation. Install https://agent-sandbox.sigs.k8s.io for full safety.",
	}, nil
}
