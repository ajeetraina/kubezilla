package remediation

import (
	"context"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// WaitRolloutHealthy implements the "RolloutHealthy" verify strategy for a
// Deployment: the rollout must complete, and then every live pod must stay
// Ready with no new restarts for the stable window. The window matters — a pod
// killed by a bad probe looks Ready for a few seconds before it dies.
func WaitRolloutHealthy(ctx context.Context, client kubernetes.Interface, namespace, name string, timeout, stable time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var baseline map[string]int32
	var since time.Time
	started := time.Now().Add(-5 * time.Second)
	for {
		// Fail fast: a pod created by this rollout that already restarted
		// (OOMKilled, crash, failing probe) will not get healthier by waiting.
		if why := newPodFailing(ctx, client, namespace, name, started); why != "" {
			return fmt.Errorf("%s/%s is not healthy after the change: %s", namespace, name, why)
		}
		ok, restarts, err := rolloutState(ctx, client, namespace, name)
		switch {
		case err != nil:
			// Transient read errors are retried until the deadline.
		case !ok:
			baseline = nil
		case baseline == nil || !sameKeys(baseline, restarts):
			baseline, since = restarts, time.Now()
		case changed(baseline, restarts):
			return fmt.Errorf("pods of %s/%s restarted after the rollout completed", namespace, name)
		case time.Since(since) >= stable:
			return nil
		}
		select {
		case <-ctx.Done():
			if err == nil {
				err = fmt.Errorf("deployment %s/%s did not become stably healthy within %s", namespace, name, timeout)
			}
			return err
		case <-time.After(2 * time.Second):
		}
	}
}

// rolloutState reports whether the rollout is complete with all live pods
// Ready, plus each live pod's total restart count.
func rolloutState(ctx context.Context, client kubernetes.Interface, namespace, name string) (bool, map[string]int32, error) {
	dep, err := client.AppsV1().Deployments(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return false, nil, err
	}
	want := int32(1)
	if dep.Spec.Replicas != nil {
		want = *dep.Spec.Replicas
	}
	st := dep.Status
	if st.ObservedGeneration < dep.Generation || st.UpdatedReplicas != want || st.AvailableReplicas != want || st.Replicas != want {
		return false, nil, nil
	}
	sel, err := metav1.LabelSelectorAsSelector(dep.Spec.Selector)
	if err != nil {
		return false, nil, err
	}
	pods, err := client.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{LabelSelector: sel.String()})
	if err != nil {
		return false, nil, err
	}
	restarts := map[string]int32{}
	for _, p := range pods.Items {
		if p.DeletionTimestamp != nil {
			continue
		}
		if !podReady(&p) {
			return false, nil, nil
		}
		var n int32
		for _, cs := range p.Status.ContainerStatuses {
			n += cs.RestartCount
		}
		restarts[p.Name] = n
	}
	return len(restarts) == int(want), restarts, nil
}

// newPodFailing reports a pod of the Deployment, created after since, that has
// restarted or is stuck pulling its image.
func newPodFailing(ctx context.Context, client kubernetes.Interface, namespace, name string, since time.Time) string {
	dep, err := client.AppsV1().Deployments(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return ""
	}
	sel, err := metav1.LabelSelectorAsSelector(dep.Spec.Selector)
	if err != nil {
		return ""
	}
	pods, err := client.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{LabelSelector: sel.String()})
	if err != nil {
		return ""
	}
	for _, p := range pods.Items {
		if p.CreationTimestamp.Time.Before(since) || p.DeletionTimestamp != nil {
			continue
		}
		for _, cs := range p.Status.ContainerStatuses {
			if cs.RestartCount > 0 {
				reason := "restarted"
				if t := cs.LastTerminationState.Terminated; t != nil && t.Reason != "" {
					reason = t.Reason
				}
				return fmt.Sprintf("new pod %s container %s %s (%d restarts)", p.Name, cs.Name, reason, cs.RestartCount)
			}
			if w := cs.State.Waiting; w != nil && (w.Reason == "ImagePullBackOff" || w.Reason == "ErrImagePull" || w.Reason == "CreateContainerConfigError") {
				return fmt.Sprintf("new pod %s container %s %s", p.Name, cs.Name, w.Reason)
			}
		}
	}
	return ""
}

func podReady(p *corev1.Pod) bool {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

func sameKeys(a, b map[string]int32) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if _, ok := b[k]; !ok {
			return false
		}
	}
	return true
}

func changed(a, b map[string]int32) bool {
	for k, v := range a {
		if b[k] != v {
			return true
		}
	}
	return false
}
