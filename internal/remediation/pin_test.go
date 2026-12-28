package remediation

import (
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	digestA = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	digestB = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

// healthyWeb is a fully rolled-out 2-replica Deployment on nginx:1.27 whose
// ready pods report the given image IDs.
func healthyWeb(imageIDs ...string) *Workload {
	d := dep("web", corev1.Container{Name: "web", Image: "nginx:1.27"})
	two := int32(2)
	d.Spec.Replicas = &two
	d.Generation = 3
	d.Status = appsv1.DeploymentStatus{ObservedGeneration: 3, Replicas: 2, UpdatedReplicas: 2, AvailableReplicas: 2, ReadyReplicas: 2}
	cur := rs("2", "nginx:1.27")
	cur.UID = "rs-2"
	ctrl := true
	w := &Workload{Deployment: d, ReplicaSets: []appsv1.ReplicaSet{cur, rs("1", "nginx:1.25")}}
	for _, id := range imageIDs {
		w.Pods = append(w.Pods, corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{OwnerReferences: []metav1.OwnerReference{{Kind: "ReplicaSet", UID: "rs-2", Controller: &ctrl}}},
			Status: corev1.PodStatus{
				Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}},
				ContainerStatuses: []corev1.ContainerStatus{{
					Name: "web", Ready: true, Image: "docker.io/library/nginx:1.27", ImageID: id,
				}},
			},
		})
	}
	return w
}

func TestPinImageDigest(t *testing.T) {
	w := healthyWeb("docker.io/library/nginx@"+digestA, "docker-pullable://nginx@"+digestA)
	p, name, ok := PlanFor(w)
	if !ok || name != "pin-image-digest" {
		t.Fatalf("want pin-image-digest, got %q ok=%v", name, ok)
	}
	a := p.Actions[0]
	if !strings.Contains(a.Patch, `"image":"nginx:1.27@`+digestA+`"`) {
		t.Errorf("should pin the running digest onto the tag, got %s", a.Patch)
	}
	if !strings.Contains(a.Rollback.Patch, `"image":"nginx:1.27"`) {
		t.Errorf("rollback should restore the tag, got %s", a.Rollback.Patch)
	}
	if p.Risk != RiskLow || p.Verify.Kind != "RolloutHealthy" {
		t.Errorf("want low risk + RolloutHealthy, got %s / %s", p.Risk, p.Verify.Kind)
	}
	if got := a.RBAC; got.Resource != "deployments" || len(got.ResourceNames) != 1 || got.ResourceNames[0] != "web" ||
		strings.Join(got.Verbs, ",") != "get,patch" {
		t.Errorf("RBAC must be get/patch on exactly this deployment, got %+v", got)
	}
}

func TestPinImageDigest_Refuses(t *testing.T) {
	for _, tc := range []struct {
		name string
		w    *Workload
	}{
		{"pods disagree on the digest", healthyWeb("nginx@"+digestA, "nginx@"+digestB)},
		{"no repo digest (locally loaded image)", healthyWeb("sha256:" + strings.Repeat("c", 64))},
		{"no ready pods", healthyWeb()},
		{"already pinned", func() *Workload {
			w := healthyWeb("nginx@" + digestA)
			w.Deployment.Spec.Template.Spec.Containers[0].Image = "nginx:1.27@" + digestA
			return w
		}()},
		{"rollout in progress", func() *Workload {
			w := healthyWeb("nginx@"+digestA, "nginx@"+digestA)
			w.Deployment.Status.UpdatedReplicas = 1
			return w
		}()},
		{"newest ReplicaSet is on another image", func() *Workload {
			w := healthyWeb("nginx@"+digestA, "nginx@"+digestA)
			w.ReplicaSets[0] = rs("2", "nginx:1.26")
			return w
		}()},
		{"pod of an old ReplicaSet only", func() *Workload {
			w := healthyWeb("nginx@"+digestA, "nginx@"+digestA)
			w.ReplicaSets[0].UID = "rs-3"
			return w
		}()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if p, ok := PinImageDigest(tc.w); ok {
				t.Errorf("must not pin, got %s", p.Actions[0].Patch)
			}
		})
	}
}

func TestPinImageDigest_FailureFixesComeFirst(t *testing.T) {
	// A healthy-looking rollout that also has an OOMKilled container: the
	// failure fix wins, pinning is only hygiene.
	w := healthyWeb("nginx@"+digestA, "nginx@"+digestA)
	w.Deployment.Spec.Template.Spec.Containers[0].Resources.Limits = corev1.ResourceList{corev1.ResourceMemory: mustQty("128Mi")}
	w.Pods[0].Status.ContainerStatuses[0].LastTerminationState.Terminated = &corev1.ContainerStateTerminated{Reason: "OOMKilled"}
	if _, name, _ := PlanFor(w); name != "oomkilled-memory-bump" {
		t.Errorf("want oomkilled-memory-bump before pinning, got %q", name)
	}
	last := Strategies[len(Strategies)-1].Name
	if last != "pin-image-digest" {
		t.Errorf("pin-image-digest must be the last strategy, last is %q", last)
	}
}

func mustQty(s string) resource.Quantity { return resource.MustParse(s) }
