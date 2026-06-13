// Package remediation defines the typed plan KubeZilla executes to fix a
// problem. The plan is deliberately *not* free-form shell: it is a list of
// well-known, reviewable Actions, each declaring the minimal RBAC it needs and
// a rollback. This is the contract that makes autonomy safe.
package remediation

import "fmt"

// ActionType enumerates the operations a plan may perform. The set is closed on
// purpose — anything outside it cannot be executed.
type ActionType string

const (
	// ActionPatch applies a strategic-merge or JSON patch to a single resource.
	ActionPatch ActionType = "PatchResource"
	// ActionScale changes the replica count of a scalable workload.
	ActionScale ActionType = "ScaleWorkload"
	// ActionRestart triggers a rollout restart of a workload.
	ActionRestart ActionType = "RestartWorkload"
	// ActionDeletePod deletes a single pod (e.g. to clear a stuck pod).
	ActionDeletePod ActionType = "DeletePod"
	// ActionCordon marks a node unschedulable.
	ActionCordon ActionType = "CordonNode"
)

// Target identifies the object an Action operates on.
type Target struct {
	Group     string `json:"group,omitempty"`
	Version   string `json:"version"`
	Resource  string `json:"resource"` // plural, e.g. "deployments"
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name"`
}

// RBAC describes the minimal permission an Action needs. KubeZilla mints an
// ephemeral ServiceAccount granting exactly these verbs on exactly this
// resource name, then tears it down.
type RBAC struct {
	APIGroup      string   `json:"apiGroup"`
	Resource      string   `json:"resource"`
	ResourceNames []string `json:"resourceNames,omitempty"`
	Verbs         []string `json:"verbs"`
}

// Action is one reviewable step. Every Action must be undoable via Rollback.
type Action struct {
	Type   ActionType `json:"type"`
	Target Target     `json:"target"`
	// Patch is the JSON/strategic-merge patch body for ActionPatch.
	Patch string `json:"patch,omitempty"`
	// Replicas is the desired count for ActionScale.
	Replicas *int32 `json:"replicas,omitempty"`
	// RBAC is the least-privilege permission this action requires.
	RBAC RBAC `json:"rbac"`
	// Rollback is the inverse action, applied automatically if Verify fails.
	Rollback *Action `json:"rollback,omitempty"`
	// Explain is a human-readable one-liner of what this does and why.
	Explain string `json:"explain"`
}

// Verify describes how KubeZilla confirms a plan worked. If it does not hold
// within Timeout, the plan's actions are rolled back.
type Verify struct {
	// Kind is the verification strategy, e.g. "RolloutHealthy", "RestartStable".
	Kind string `json:"kind"`
	// Target is the object to check.
	Target Target `json:"target"`
	// TimeoutSeconds bounds how long to wait for success.
	TimeoutSeconds int `json:"timeoutSeconds"`
}

// RiskLevel is the assessed blast radius of a plan.
type RiskLevel string

const (
	RiskLow      RiskLevel = "low"
	RiskMedium   RiskLevel = "medium"
	RiskHigh     RiskLevel = "high"
	RiskCritical RiskLevel = "critical"
)

// Plan is the full, typed remediation the agent proposes for one incident.
type Plan struct {
	Summary    string    `json:"summary"`
	RootCause  string    `json:"rootCause"`
	Confidence float64   `json:"confidence"`
	Risk       RiskLevel `json:"risk"`
	Actions    []Action  `json:"actions"`
	Verify     Verify    `json:"verify"`
}

// Validate enforces the safety invariants that make a plan executable:
// a known action type, a target, declared RBAC, and a rollback for every
// mutating action. A plan that fails validation is never applied.
func (p *Plan) Validate() error {
	if len(p.Actions) == 0 {
		return fmt.Errorf("plan has no actions")
	}
	for i, a := range p.Actions {
		if !knownAction(a.Type) {
			return fmt.Errorf("action %d: unknown action type %q", i, a.Type)
		}
		if a.Target.Name == "" || a.Target.Resource == "" {
			return fmt.Errorf("action %d (%s): incomplete target", i, a.Type)
		}
		if len(a.RBAC.Verbs) == 0 {
			return fmt.Errorf("action %d (%s): no RBAC verbs declared", i, a.Type)
		}
		if a.Rollback == nil {
			return fmt.Errorf("action %d (%s): no rollback declared — refusing (no rollback, no apply)", i, a.Type)
		}
	}
	if p.Verify.Kind == "" {
		return fmt.Errorf("plan has no verify strategy")
	}
	return nil
}

func knownAction(t ActionType) bool {
	switch t {
	case ActionPatch, ActionScale, ActionRestart, ActionDeletePod, ActionCordon:
		return true
	default:
		return false
	}
}
