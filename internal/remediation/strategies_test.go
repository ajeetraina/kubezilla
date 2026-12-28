package remediation

import (
	"context"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func dep(name string, c corev1.Container) *appsv1.Deployment {
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "shop", UID: "dep-uid"},
		Spec: appsv1.DeploymentSpec{
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": name}},
			Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{c}}},
		},
	}
}

func rs(rev, image string) appsv1.ReplicaSet {
	return appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{"deployment.kubernetes.io/revision": rev}},
		Spec:       appsv1.ReplicaSetSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "web", Image: image}}}}},
	}
}

func waitingPod(container, image, reason string) corev1.Pod {
	return corev1.Pod{Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{
		Name: container, Image: image, State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: reason}},
	}}}}
}

func TestImagePullRollback(t *testing.T) {
	w := &Workload{
		Deployment:  dep("web", corev1.Container{Name: "web", Image: "nginx:1.99-typo"}),
		Pods:        []corev1.Pod{waitingPod("web", "nginx:1.99-typo", "ImagePullBackOff")},
		ReplicaSets: []appsv1.ReplicaSet{rs("3", "nginx:1.99-typo"), rs("2", "nginx:1.27-alpine"), rs("1", "nginx:1.25")},
	}
	p, name, ok := PlanFor(w)
	if !ok || name != "image-pull-rollback" {
		t.Fatalf("want image-pull-rollback, got %q ok=%v", name, ok)
	}
	if !strings.Contains(p.Actions[0].Patch, `"image":"nginx:1.27-alpine"`) {
		t.Errorf("should roll back to the previous revision's image, got %s", p.Actions[0].Patch)
	}
	if !strings.Contains(p.Actions[0].Rollback.Patch, `"image":"nginx:1.99-typo"`) {
		t.Errorf("rollback should restore the current image, got %s", p.Actions[0].Rollback.Patch)
	}
}

func TestImagePullRollback_NoHistory(t *testing.T) {
	w := &Workload{
		Deployment:  dep("web", corev1.Container{Name: "web", Image: "nginx:1.99-typo"}),
		Pods:        []corev1.Pod{waitingPod("web", "nginx:1.99-typo", "ErrImagePull")},
		ReplicaSets: []appsv1.ReplicaSet{rs("1", "nginx:1.99-typo")},
	}
	if _, _, ok := PlanFor(w); ok {
		t.Error("a first rollout with a bad image has nothing to roll back to")
	}
}

func TestOOMKilledMemoryBump(t *testing.T) {
	c := corev1.Container{Name: "worker", Resources: corev1.ResourceRequirements{Limits: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("128Mi")}}}
	oom := corev1.Pod{Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{
		Name: "worker", LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "OOMKilled"}},
	}}}}
	p, name, ok := PlanFor(&Workload{Deployment: dep("worker", c), Pods: []corev1.Pod{oom}})
	if !ok || name != "oomkilled-memory-bump" {
		t.Fatalf("want oomkilled-memory-bump, got %q ok=%v", name, ok)
	}
	if !strings.Contains(p.Actions[0].Patch, `"memory":"256Mi"`) || !strings.Contains(p.Actions[0].Rollback.Patch, `"memory":"128Mi"`) {
		t.Errorf("want 128Mi → 256Mi with rollback, got %s / %s", p.Actions[0].Patch, p.Actions[0].Rollback.Patch)
	}
	if p.Risk != RiskMedium {
		t.Errorf("a memory bump changes scheduling: want medium risk, got %s", p.Risk)
	}

	// Capped at 4Gi, and never applied without a limit or above the cap.
	c.Resources.Limits[corev1.ResourceMemory] = resource.MustParse("3Gi")
	if p, _, _ := PlanFor(&Workload{Deployment: dep("worker", c), Pods: []corev1.Pod{oom}}); p == nil || !strings.Contains(p.Actions[0].Patch, `"memory":"4Gi"`) {
		t.Errorf("want the bump capped at 4Gi, got %+v", p)
	}
	c.Resources.Limits[corev1.ResourceMemory] = resource.MustParse("4Gi")
	if _, _, ok := PlanFor(&Workload{Deployment: dep("worker", c), Pods: []corev1.Pod{oom}}); ok {
		t.Error("no automatic bump at or above 4Gi")
	}
	c.Resources.Limits = nil
	if _, _, ok := PlanFor(&Workload{Deployment: dep("worker", c), Pods: []corev1.Pod{oom}}); ok {
		t.Error("no automatic bump without a memory limit")
	}
}

func TestPlanFor_HealthyWorkload(t *testing.T) {
	w := &Workload{Deployment: dep("web", corev1.Container{Name: "web", Image: "nginx", Ports: []corev1.ContainerPort{{ContainerPort: 80}}})}
	if _, _, ok := PlanFor(w); ok {
		t.Error("a healthy workload must not get a plan")
	}
}

func TestResolveDeployment(t *testing.T) {
	ctrl := true
	d := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "web", UID: "d"}}
	r := &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "web-1", UID: "r",
		OwnerReferences: []metav1.OwnerReference{{Kind: "Deployment", Name: "web", UID: "d", Controller: &ctrl}}}}
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "web-1-a",
		OwnerReferences: []metav1.OwnerReference{{Kind: "ReplicaSet", Name: "web-1", UID: "r", Controller: &ctrl}}}}
	bare := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "debug"}}
	c := fake.NewSimpleClientset(d, r, p, bare)

	if got, err := ResolveDeployment(context.Background(), c, "Pod", "shop", "web-1-a"); err != nil || got != "web" {
		t.Errorf("pod → deployment: got %q, %v", got, err)
	}
	if _, err := ResolveDeployment(context.Background(), c, "Pod", "shop", "debug"); err == nil {
		t.Error("a bare pod has no Deployment to fix")
	}
}
