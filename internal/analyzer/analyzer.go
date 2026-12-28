// Package analyzer holds read-only cluster scanners that produce Findings.
//
// Analyzers are intentionally side-effect free: they only ever GET/LIST. This
// is the "observe" stage of the KubeZilla loop and the easiest, highest-impact
// place for the community to contribute.
package analyzer

import (
	"context"

	"k8s.io/client-go/kubernetes"
)

// Severity ranks how serious a Finding is.
type Severity string

const (
	SeverityInfo     Severity = "info"
	SeverityWarning  Severity = "warning"
	SeverityCritical Severity = "critical"
)

// ResourceRef identifies the Kubernetes object a Finding is about.
type ResourceRef struct {
	Kind      string `json:"kind"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name"`
}

func (r ResourceRef) String() string {
	if r.Namespace == "" {
		return r.Kind + "/" + r.Name
	}
	return r.Kind + " " + r.Namespace + "/" + r.Name
}

// Finding is a single observed problem.
type Finding struct {
	Resource ResourceRef `json:"resource"`
	Severity Severity    `json:"severity"`
	Reason   string      `json:"reason"`
	Message  string      `json:"message"`
	// Details carries structured facts (probe ports, image, restart counts, ...)
	// that the reasoning stage and remediation strategies consume.
	Details map[string]string `json:"details,omitempty"`
}

// Scope narrows what an analyzer looks at.
type Scope struct {
	// Namespace, when empty, means all namespaces the client can see.
	Namespace string
}

// Analyzer scans the cluster and returns Findings. Implementations MUST be
// read-only.
type Analyzer interface {
	// Name is a short identifier, e.g. "pod".
	Name() string
	// Analyze returns any findings for the given scope.
	Analyze(ctx context.Context, client kubernetes.Interface, scope Scope) ([]Finding, error)
}

// Registry is the ordered set of analyzers to run.
type Registry struct {
	analyzers []Analyzer
}

// DefaultRegistry returns the analyzers enabled out of the box. It is fully
// offline: it only talks to the API server.
func DefaultRegistry() *Registry { return NewDefaultRegistry(Options{}) }

// Options tunes the default analyzers.
type Options struct {
	// Signatures enables image signature checks (e.g. a CosignVerifier).
	Signatures SignatureVerifier
}

// NewDefaultRegistry returns the default analyzers configured with o.
func NewDefaultRegistry(o Options) *Registry {
	return &Registry{analyzers: []Analyzer{
		&PodAnalyzer{},
		&DeploymentAnalyzer{},
		&EventAnalyzer{},
		&ImageAnalyzer{Signatures: o.Signatures},
	}}
}

// Register adds an analyzer (used by community extensions and tests).
func (r *Registry) Register(a Analyzer) { r.analyzers = append(r.analyzers, a) }

// Analyzers returns the registered analyzers.
func (r *Registry) Analyzers() []Analyzer { return r.analyzers }

// Run executes every analyzer and aggregates their findings. An error from one
// analyzer does not stop the others; the first error is returned alongside the
// findings that did succeed.
func (r *Registry) Run(ctx context.Context, client kubernetes.Interface, scope Scope) ([]Finding, error) {
	var all []Finding
	var firstErr error
	for _, a := range r.analyzers {
		found, err := a.Analyze(ctx, client, scope)
		if err != nil && firstErr == nil {
			firstErr = err
		}
		all = append(all, found...)
	}
	return all, firstErr
}
