package analyzer

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// PodAnalyzer flags pods that are not healthy: crash loops, image pull errors,
// pending/unschedulable, and OOMKills.
type PodAnalyzer struct{}

func (PodAnalyzer) Name() string { return "pod" }

func (PodAnalyzer) Analyze(ctx context.Context, client kubernetes.Interface, scope Scope) ([]Finding, error) {
	pods, err := client.CoreV1().Pods(scope.Namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("list pods: %w", err)
	}

	var findings []Finding
	for i := range pods.Items {
		pod := &pods.Items[i]
		ref := ResourceRef{Kind: "Pod", Namespace: pod.Namespace, Name: pod.Name}

		// Pending pods that can't schedule.
		if pod.Status.Phase == corev1.PodPending {
			for _, cond := range pod.Status.Conditions {
				if cond.Type == corev1.PodScheduled && cond.Status == corev1.ConditionFalse {
					findings = append(findings, Finding{
						Resource: ref,
						Severity: SeverityWarning,
						Reason:   cond.Reason,
						Message:  cond.Message,
						Details:  map[string]string{"phase": string(pod.Status.Phase)},
					})
				}
			}
		}

		for _, cs := range pod.Status.ContainerStatuses {
			if cs.State.Waiting != nil {
				reason := cs.State.Waiting.Reason
				switch reason {
				case "CrashLoopBackOff", "ImagePullBackOff", "ErrImagePull", "CreateContainerConfigError":
					sev := SeverityCritical
					if reason == "ImagePullBackOff" || reason == "ErrImagePull" {
						sev = SeverityWarning
					}
					findings = append(findings, Finding{
						Resource: ref,
						Severity: sev,
						Reason:   reason,
						Message:  cs.State.Waiting.Message,
						Details: map[string]string{
							"container":     cs.Name,
							"image":         cs.Image,
							"restartCount":  fmt.Sprintf("%d", cs.RestartCount),
							"livenessProbe": probeSummary(podContainer(pod, cs.Name)),
						},
					})
				}
			}
			// OOMKilled in the last termination.
			if cs.LastTerminationState.Terminated != nil && cs.LastTerminationState.Terminated.Reason == "OOMKilled" {
				findings = append(findings, Finding{
					Resource: ref,
					Severity: SeverityCritical,
					Reason:   "OOMKilled",
					Message:  fmt.Sprintf("container %q was OOMKilled", cs.Name),
					Details: map[string]string{
						"container": cs.Name,
						"image":     cs.Image,
					},
				})
			}
		}
	}
	return findings, nil
}

// podContainer returns the named container spec, or nil.
func podContainer(pod *corev1.Pod, name string) *corev1.Container {
	for i := range pod.Spec.Containers {
		if pod.Spec.Containers[i].Name == name {
			return &pod.Spec.Containers[i]
		}
	}
	return nil
}

// probeSummary renders a liveness probe's target for the details map, which
// remediation strategies use to spot misconfigured probes.
func probeSummary(c *corev1.Container) string {
	if c == nil || c.LivenessProbe == nil {
		return ""
	}
	if h := c.LivenessProbe.HTTPGet; h != nil {
		return fmt.Sprintf("httpGet %s:%s", h.Path, h.Port.String())
	}
	if t := c.LivenessProbe.TCPSocket; t != nil {
		return fmt.Sprintf("tcp %s", t.Port.String())
	}
	return "exec"
}
