package analyzer

import (
	"context"
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// DeploymentAnalyzer flags deployments that have not reached their desired
// replica count.
type DeploymentAnalyzer struct{}

func (DeploymentAnalyzer) Name() string { return "deployment" }

func (DeploymentAnalyzer) Analyze(ctx context.Context, client kubernetes.Interface, scope Scope) ([]Finding, error) {
	deps, err := client.AppsV1().Deployments(scope.Namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("list deployments: %w", err)
	}

	var findings []Finding
	for i := range deps.Items {
		d := &deps.Items[i]
		desired := int32(1)
		if d.Spec.Replicas != nil {
			desired = *d.Spec.Replicas
		}
		if d.Status.AvailableReplicas < desired {
			findings = append(findings, Finding{
				Resource: ResourceRef{Kind: "Deployment", Namespace: d.Namespace, Name: d.Name},
				Severity: SeverityWarning,
				Reason:   "ReplicasUnavailable",
				Message: fmt.Sprintf("%d/%d replicas available",
					d.Status.AvailableReplicas, desired),
				Details: map[string]string{
					"desired":   fmt.Sprintf("%d", desired),
					"available": fmt.Sprintf("%d", d.Status.AvailableReplicas),
					"updated":   fmt.Sprintf("%d", d.Status.UpdatedReplicas),
				},
			})
		}
	}
	return findings, nil
}
