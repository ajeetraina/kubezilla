package remediation

import "testing"

func validAction() Action {
	return Action{
		Type:   ActionPatch,
		Target: Target{Version: "apps/v1", Resource: "deployments", Namespace: "payments", Name: "checkout"},
		Patch:  `{"spec":{"template":{"spec":{"containers":[{"name":"checkout","livenessProbe":{"httpGet":{"port":3000}}}]}}}}`,
		RBAC:   RBAC{APIGroup: "apps", Resource: "deployments", ResourceNames: []string{"checkout"}, Verbs: []string{"get", "patch"}},
		Rollback: &Action{
			Type:   ActionPatch,
			Target: Target{Version: "apps/v1", Resource: "deployments", Namespace: "payments", Name: "checkout"},
			RBAC:   RBAC{APIGroup: "apps", Resource: "deployments", Verbs: []string{"patch"}},
		},
		Explain: "point liveness probe at the port the app listens on",
	}
}

func validPlan() *Plan {
	return &Plan{
		Summary:    "fix checkout liveness probe",
		RootCause:  "probe targets :8080, app listens on :3000",
		Confidence: 0.93,
		Risk:       RiskLow,
		Actions:    []Action{validAction()},
		Verify:     Verify{Kind: "RolloutHealthy", Target: Target{Resource: "deployments", Name: "checkout"}, TimeoutSeconds: 120},
	}
}

func TestValidate_OK(t *testing.T) {
	if err := validPlan().Validate(); err != nil {
		t.Fatalf("expected valid plan, got: %v", err)
	}
}

func TestValidate_RejectsMissingRollback(t *testing.T) {
	p := validPlan()
	p.Actions[0].Rollback = nil
	if err := p.Validate(); err == nil {
		t.Fatal("expected rejection: no rollback, no apply")
	}
}

func TestValidate_RejectsUnknownAction(t *testing.T) {
	p := validPlan()
	p.Actions[0].Type = "RunleashChaos"
	if err := p.Validate(); err == nil {
		t.Fatal("expected rejection of unknown action type")
	}
}

func TestValidate_RejectsNoRBAC(t *testing.T) {
	p := validPlan()
	p.Actions[0].RBAC.Verbs = nil
	if err := p.Validate(); err == nil {
		t.Fatal("expected rejection of action with no declared RBAC verbs")
	}
}

func TestValidate_RejectsNoActions(t *testing.T) {
	p := validPlan()
	p.Actions = nil
	if err := p.Validate(); err == nil {
		t.Fatal("expected rejection of plan with no actions")
	}
}
