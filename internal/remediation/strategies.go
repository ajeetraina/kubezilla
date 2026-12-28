package remediation

import (
	"context"
	"fmt"
	"sort"
	"strconv"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// Workload is everything a strategy may look at to plan a fix: the
// Deployment, its live pods and its rollout history. Strategies are pure
// functions of a Workload, so they are deterministic and unit-testable.
type Workload struct {
	Deployment  *appsv1.Deployment
	Pods        []corev1.Pod
	ReplicaSets []appsv1.ReplicaSet // owned by the Deployment, newest revision first
}

// Strategy turns a Workload into a typed, validated Plan, or reports that it
// does not apply. Strategies never call the API server.
type Strategy struct {
	Name string
	Plan func(*Workload) (*Plan, bool)
}

// Strategies is the closed set of fixes KubeZilla can apply. Each one is
// narrow, reversible and verified; anything else is left to a human.
//
// Order matters: PlanFor picks the first match, so failure fixes come first
// and hygiene fixes (which only apply to healthy workloads) come last.
var Strategies = []Strategy{
	{Name: "probe-port-mismatch", Plan: func(w *Workload) (*Plan, bool) { return ProbePortMismatch(w.Deployment) }},
	{Name: "image-pull-rollback", Plan: ImagePullRollback},
	{Name: "oomkilled-memory-bump", Plan: OOMKilledMemoryBump},
	{Name: "pin-image-digest", Plan: PinImageDigest},
}

// PlanFor runs every strategy and returns the first plan that applies.
func PlanFor(w *Workload) (*Plan, string, bool) {
	for _, s := range Strategies {
		if p, ok := s.Plan(w); ok {
			return p, s.Name, true
		}
	}
	return nil, "", false
}

// LoadWorkload reads a Deployment with its pods and ReplicaSets.
func LoadWorkload(ctx context.Context, client kubernetes.Interface, namespace, name string) (*Workload, error) {
	dep, err := client.AppsV1().Deployments(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	sel, err := metav1.LabelSelectorAsSelector(dep.Spec.Selector)
	if err != nil {
		return nil, err
	}
	w := &Workload{Deployment: dep}
	pods, err := client.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{LabelSelector: sel.String()})
	if err != nil {
		return nil, err
	}
	w.Pods = pods.Items
	rss, err := client.AppsV1().ReplicaSets(namespace).List(ctx, metav1.ListOptions{LabelSelector: sel.String()})
	if err != nil {
		return nil, err
	}
	for _, rs := range rss.Items {
		if ref := metav1.GetControllerOf(&rs); ref != nil && ref.UID == dep.UID {
			w.ReplicaSets = append(w.ReplicaSets, rs)
		}
	}
	sort.Slice(w.ReplicaSets, func(i, j int) bool { return revision(&w.ReplicaSets[i]) > revision(&w.ReplicaSets[j]) })
	return w, nil
}

// ResolveDeployment maps a finding's resource (a Pod or a Deployment) to the
// Deployment that owns it.
func ResolveDeployment(ctx context.Context, client kubernetes.Interface, kind, namespace, name string) (string, error) {
	switch kind {
	case "Deployment":
		return name, nil
	case "Pod":
		pod, err := client.CoreV1().Pods(namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return "", err
		}
		ref := metav1.GetControllerOf(pod)
		if ref == nil || ref.Kind != "ReplicaSet" {
			return "", fmt.Errorf("pod %s/%s is not managed by a Deployment — KubeZilla only fixes Deployments today", namespace, name)
		}
		rs, err := client.AppsV1().ReplicaSets(namespace).Get(ctx, ref.Name, metav1.GetOptions{})
		if err != nil {
			return "", err
		}
		if up := metav1.GetControllerOf(rs); up != nil && up.Kind == "Deployment" {
			return up.Name, nil
		}
		return "", fmt.Errorf("ReplicaSet %s/%s is not managed by a Deployment", namespace, ref.Name)
	default:
		return "", fmt.Errorf("no automatic fixes for %s yet", kind)
	}
}

func revision(rs *appsv1.ReplicaSet) int64 {
	n, _ := strconv.ParseInt(rs.Annotations["deployment.kubernetes.io/revision"], 10, 64)
	return n
}

func deploymentTarget(d *appsv1.Deployment) (Target, RBAC) {
	return Target{Group: "apps", Version: "v1", Resource: "deployments", Namespace: d.Namespace, Name: d.Name},
		RBAC{APIGroup: "apps", Resource: "deployments", ResourceNames: []string{d.Name}, Verbs: []string{"get", "patch"}}
}

func validated(p *Plan) (*Plan, bool) {
	if p.Validate() != nil {
		return nil, false
	}
	return p, true
}

// ImagePullRollback handles a rollout stuck on an image that cannot be
// pulled (typo, missing tag, private registry): it puts the container back on
// the image of the previous revision.
func ImagePullRollback(w *Workload) (*Plan, bool) {
	d := w.Deployment
	for _, c := range d.Spec.Template.Spec.Containers {
		if !containerWaiting(w.Pods, c.Name, c.Image, "ImagePullBackOff", "ErrImagePull", "InvalidImageName") {
			continue
		}
		prev := ""
		for i := range w.ReplicaSets {
			if img := rsImage(&w.ReplicaSets[i], c.Name); img != "" && img != c.Image {
				prev = img
				break
			}
		}
		if prev == "" {
			continue
		}
		target, rbac := deploymentTarget(d)
		return validated(&Plan{
			Summary:    fmt.Sprintf("Roll container %q of %s/%s back to %s", c.Name, d.Namespace, d.Name, prev),
			RootCause:  fmt.Sprintf("image %q cannot be pulled, so the new pods never start; the previous revision ran %q", c.Image, prev),
			Confidence: 0.9,
			Risk:       RiskLow,
			Actions: []Action{{
				Type: ActionPatch, Target: target, RBAC: rbac,
				Patch:   containerPatch(c.Name, map[string]interface{}{"image": prev}),
				Explain: fmt.Sprintf("set container %q image %s → %s", c.Name, c.Image, prev),
				Rollback: &Action{Type: ActionPatch, Target: target, RBAC: rbac,
					Patch:   containerPatch(c.Name, map[string]interface{}{"image": c.Image}),
					Explain: fmt.Sprintf("restore container %q image %s", c.Name, c.Image)},
			}},
			Verify: Verify{Kind: "RolloutHealthy", Target: target, TimeoutSeconds: 180},
		})
	}
	return nil, false
}

// maxMemoryLimit caps how far an automatic memory bump may go; beyond it a
// human should look at the leak or the sizing.
var maxMemoryLimit = resource.MustParse("4Gi")

// OOMKilledMemoryBump handles a container killed for exceeding its memory
// limit: it doubles the limit, up to 4Gi.
func OOMKilledMemoryBump(w *Workload) (*Plan, bool) {
	d := w.Deployment
	for _, c := range d.Spec.Template.Spec.Containers {
		if !containerOOMKilled(w.Pods, c.Name) {
			continue
		}
		limit, ok := c.Resources.Limits[corev1.ResourceMemory]
		if !ok || limit.IsZero() || limit.Cmp(maxMemoryLimit) >= 0 {
			continue // no limit (node-level OOM) or already large: not a safe automatic fix
		}
		next := limit.DeepCopy()
		next.Add(limit)
		if next.Cmp(maxMemoryLimit) > 0 {
			next = maxMemoryLimit.DeepCopy()
		}
		target, rbac := deploymentTarget(d)
		mem := func(q resource.Quantity) map[string]interface{} {
			return map[string]interface{}{"resources": map[string]interface{}{"limits": map[string]interface{}{"memory": q.String()}}}
		}
		return validated(&Plan{
			Summary:    fmt.Sprintf("Raise the memory limit of %q in %s/%s from %s to %s", c.Name, d.Namespace, d.Name, limit.String(), next.String()),
			RootCause:  fmt.Sprintf("container %q was OOMKilled: it needs more than its %s memory limit", c.Name, limit.String()),
			Confidence: 0.8,
			Risk:       RiskMedium,
			Actions: []Action{{
				Type: ActionPatch, Target: target, RBAC: rbac,
				Patch:   containerPatch(c.Name, mem(next)),
				Explain: fmt.Sprintf("set container %q memory limit %s → %s", c.Name, limit.String(), next.String()),
				Rollback: &Action{Type: ActionPatch, Target: target, RBAC: rbac,
					Patch:   containerPatch(c.Name, mem(limit)),
					Explain: fmt.Sprintf("restore container %q memory limit %s", c.Name, limit.String())},
			}},
			Verify: Verify{Kind: "RolloutHealthy", Target: target, TimeoutSeconds: 180},
		})
	}
	return nil, false
}

func containerWaiting(pods []corev1.Pod, container, image string, reasons ...string) bool {
	for _, p := range pods {
		for _, cs := range p.Status.ContainerStatuses {
			if cs.Name != container || cs.State.Waiting == nil {
				continue
			}
			// Only pods on the current spec count; old pods may show other images.
			if cs.Image != "" && cs.Image != image && !imageMatches(cs.Image, image) {
				continue
			}
			for _, r := range reasons {
				if cs.State.Waiting.Reason == r {
					return true
				}
			}
		}
	}
	return false
}

// imageMatches tolerates the registry prefix the kubelet adds
// (nginx:1.27 vs docker.io/library/nginx:1.27).
func imageMatches(status, spec string) bool {
	return len(status) >= len(spec) && status[len(status)-len(spec):] == spec
}

func containerOOMKilled(pods []corev1.Pod, container string) bool {
	for _, p := range pods {
		for _, cs := range p.Status.ContainerStatuses {
			if cs.Name != container {
				continue
			}
			if t := cs.LastTerminationState.Terminated; t != nil && t.Reason == "OOMKilled" {
				return true
			}
			if t := cs.State.Terminated; t != nil && t.Reason == "OOMKilled" {
				return true
			}
		}
	}
	return false
}

func rsImage(rs *appsv1.ReplicaSet, container string) string {
	for _, c := range rs.Spec.Template.Spec.Containers {
		if c.Name == container {
			return c.Image
		}
	}
	return ""
}
