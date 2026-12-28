// Package v1alpha1 defines KubeZilla's CRD API types.
//
// These describe the GitOps-native, operator-mode surface: declare autonomous
// SRE Agents in Git, and inspect detected Incidents and proposed
// RemediationPlans as first-class Kubernetes objects (`kubectl get incidents`).
//
// The operator that reconciles these types lands in v0.3 (see ROADMAP.md); the
// types and CRDs are defined now so the API is stable from day one.
package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// GroupName is the API group for KubeZilla resources.
const GroupName = "agents.kubezilla.dev"

// Version is the API version.
const Version = "v1alpha1"

// AgentScope narrows what an Agent watches and may act on.
type AgentScope struct {
	// Namespaces the agent is responsible for. Empty means cluster-wide.
	Namespaces []string `json:"namespaces,omitempty"`
}

// SandboxSpec configures the kernel-isolated execution substrate.
type SandboxSpec struct {
	// Runtime is "gvisor" or "kata".
	// +kubebuilder:validation:Enum=gvisor;kata
	Runtime string `json:"runtime,omitempty"`
	// TTLSeconds bounds how long the sandbox and its scoped token live.
	TTLSeconds int `json:"ttlSeconds,omitempty"`
}

// AgentSpec is the desired state of an autonomous SRE Agent.
type AgentSpec struct {
	Scope AgentScope `json:"scope,omitempty"`
	// Autonomy is "observe", "assisted", "auto-safe" or "autonomous".
	// +kubebuilder:validation:Enum=observe;assisted;auto-safe;autonomous
	Autonomy string `json:"autonomy,omitempty"`
	// Model is the LLM model id (e.g. claude-opus-5-5).
	Model string `json:"model,omitempty"`
	// Sandbox configures isolated execution.
	Sandbox SandboxSpec `json:"sandbox,omitempty"`
	// PolicyRef names an OPA/Rego policy ConfigMap that gates remediation.
	PolicyRef string `json:"policyRef,omitempty"`
}

// AgentStatus is the observed state of an Agent.
type AgentStatus struct {
	Phase          string             `json:"phase,omitempty"`
	LastScanTime   metav1.Time        `json:"lastScanTime,omitempty"`
	OpenIncidents  int                `json:"openIncidents,omitempty"`
	ActionsApplied int                `json:"actionsApplied,omitempty"`
	Conditions     []metav1.Condition `json:"conditions,omitempty"`
}

// Agent is a standing autonomous SRE scoped to namespaces.
//
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
type Agent struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   AgentSpec   `json:"spec,omitempty"`
	Status AgentStatus `json:"status,omitempty"`
}

// IncidentSpec captures a detected problem and its diagnosis.
type IncidentSpec struct {
	AgentRef   string  `json:"agentRef,omitempty"`
	Summary    string  `json:"summary"`
	RootCause  string  `json:"rootCause,omitempty"`
	Confidence float64 `json:"confidence,omitempty"`
	Severity   string  `json:"severity,omitempty"`
}

// IncidentStatus tracks remediation progress for an Incident.
type IncidentStatus struct {
	// Phase is one of: Detected, Planned, AwaitingApproval, Remediating, Verified, RolledBack, Escalated.
	Phase           string `json:"phase,omitempty"`
	RemediationPlan string `json:"remediationPlan,omitempty"`
}

// Incident is a detected problem, inspectable via `kubectl get incidents`.
//
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
type Incident struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   IncidentSpec   `json:"spec,omitempty"`
	Status IncidentStatus `json:"status,omitempty"`
}
