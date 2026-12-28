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

	// Events outlive the pods they describe (by an hour, by default). Warnings
	// about pods that are already gone are history, not findings.
	livePods := map[string]bool{}
	podsKnown := false
	if pods, perr := client.CoreV1().Pods(scope.Namespace).List(ctx, metav1.ListOptions{}); perr == nil {
		podsKnown = true
		for _, p := range pods.Items {
			livePods[p.Namespace+"/"+p.Name] = true
		}
	}

	var findings []Finding
	for i := range events.Items {
		e := &events.Items[i]
		if e.Type != corev1.EventTypeWarning {
			continue
		}
		if podsKnown && e.InvolvedObject.Kind == "Pod" && !livePods[e.InvolvedObject.Namespace+"/"+e.InvolvedObject.Name] {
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
