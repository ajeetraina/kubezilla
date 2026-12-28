package remediation

import (
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

func deployment(port int32, probe intstr.IntOrString) *appsv1.Deployment {
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "checkout", Namespace: "shop"},
		Spec: appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
			Containers: []corev1.Container{{
				Name:  "app",
				Ports: []corev1.ContainerPort{{Name: "http", ContainerPort: port}},
				LivenessProbe: &corev1.Probe{ProbeHandler: corev1.ProbeHandler{
					HTTPGet: &corev1.HTTPGetAction{Path: "/", Port: probe},
				}},
			}},
		}}},
	}
}

func TestProbePortMismatch_FixesWrongPort(t *testing.T) {
	plan, ok := ProbePortMismatch(deployment(3000, intstr.FromInt32(8080)))
	if !ok {
		t.Fatal("expected a plan for a probe on the wrong port")
	}
	if err := plan.Validate(); err != nil {
		t.Fatalf("plan invalid: %v", err)
	}
	a := plan.Actions[0]
	if !strings.Contains(a.Patch, `"port":3000`) || !strings.Contains(a.Patch, `"name":"app"`) {
		t.Errorf("patch = %s, want port 3000 on container app", a.Patch)
	}
	if !strings.Contains(a.Rollback.Patch, `"port":8080`) {
		t.Errorf("rollback = %s, want original port 8080", a.Rollback.Patch)
	}
	if got := a.RBAC.ResourceNames; len(got) != 1 || got[0] != "checkout" {
		t.Errorf("RBAC must be scoped to the one deployment, got %v", got)
	}
}

func TestProbePortMismatch_IgnoresHealthyProbes(t *testing.T) {
	for name, d := range map[string]*appsv1.Deployment{
		"matching number": deployment(3000, intstr.FromInt32(3000)),
		"matching name":   deployment(3000, intstr.FromString("http")),
	} {
		if _, ok := ProbePortMismatch(d); ok {
			t.Errorf("%s: unexpected plan for a correct probe", name)
		}
	}
}

func TestProbePortMismatch_WrongNamedPort(t *testing.T) {
	plan, ok := ProbePortMismatch(deployment(3000, intstr.FromString("metrics")))
	if !ok {
		t.Fatal("expected a plan for a probe on an unknown named port")
	}
	if !strings.Contains(plan.Actions[0].Rollback.Patch, `"port":"metrics"`) {
		t.Errorf("rollback should restore the named port, got %s", plan.Actions[0].Rollback.Patch)
	}
}
