package analyzer

import (
	"context"
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// EventAnalyzer surfaces recent Warning events, which often carry the clearest
// signal about why something is failing (FailedScheduling, BackOff, Unhealthy).
type EventAnalyzer struct{}

func (EventAnalyzer) Name() string { return "event" }

func (EventAnalyzer) Analyze(ctx context.Context, client kubernetes.Interface, scope Scope) ([]Finding, error) {
	events, err := client.CoreV1().Events(scope.Namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("list events: %w", err)
	}

	var findings []Finding
	for i := range events.Items {
		e := &events.Items[i]
		if e.Type != corev1.EventTypeWarning {
			continue
		}
		// Skip noisy, low-signal reasons.
		if strings.EqualFold(e.Reason, "FailedMount") && e.Count < 3 {
			continue
		}
		findings = append(findings, Finding{
			Resource: ResourceRef{
				Kind:      e.InvolvedObject.Kind,
				Namespace: e.InvolvedObject.Namespace,
				Name:      e.InvolvedObject.Name,
			},
			Severity: SeverityWarning,
			Reason:   e.Reason,
			Message:  e.Message,
			Details: map[string]string{
				"count":          fmt.Sprintf("%d", e.Count),
				"reportingEvent": e.Source.Component,
			},
		})
	}
	return findings, nil
}
