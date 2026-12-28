package dashboard

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/ajeetraina/kubezilla/internal/kube"
	"github.com/ajeetraina/kubezilla/internal/sandbox"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
)

// brokenShop is checkout listening on :3000 with a liveness probe on :8080,
// owned Pod → ReplicaSet → Deployment, plus a bare pod.
func brokenShop(t *testing.T, enableActions bool) *Server {
	t.Helper()
	isolateConfig(t)
	ctrl := true
	labels := map[string]string{"app": "checkout"}
	d := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "checkout", UID: "dep"},
		Spec: appsv1.DeploymentSpec{
			Selector: &metav1.LabelSelector{MatchLabels: labels},
			Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{
				Name: "checkout", Ports: []corev1.ContainerPort{{ContainerPort: 3000}},
				LivenessProbe: &corev1.Probe{ProbeHandler: corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Port: intstr.FromInt32(8080)}}},
			}}}},
		},
	}
	rs := &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "checkout-1", UID: "rs", Labels: labels,
		OwnerReferences: []metav1.OwnerReference{{Kind: "Deployment", Name: "checkout", UID: "dep", Controller: &ctrl}}}}
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "checkout-1-a", Labels: labels,
		OwnerReferences: []metav1.OwnerReference{{Kind: "ReplicaSet", Name: "checkout-1", UID: "rs", Controller: &ctrl}}}}
	bare := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "debug"}}
	return New(&kube.Clients{Typed: fake.NewSimpleClientset(d, rs, pod, bare), Dynamic: dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())},
		Options{Addr: "127.0.0.1:7878", EnableActions: enableActions})
}

func planFix(t *testing.T, s *Server, body string) fixJob {
	t.Helper()
	rec := doBody(t, s, "POST", "/api/fix/plan", body, mutate)
	if rec.Code != 200 {
		t.Fatalf("plan: %d %s", rec.Code, rec.Body)
	}
	var j fixJob
	if err := json.Unmarshal(rec.Body.Bytes(), &j); err != nil {
		t.Fatal(err)
	}
	return j
}

func TestFixPlanFromPodFinding(t *testing.T) {
	s := brokenShop(t, false)
	j := planFix(t, s, `{"kind":"Pod","namespace":"shop","name":"checkout-1-a"}`)
	if j.Plan == nil || j.Strategy != "probe-port-mismatch" || j.Deployment != "checkout" || j.State != "planned" {
		t.Fatalf("unexpected plan: %+v", j)
	}
	if rbac := j.Plan.Actions[0].RBAC; len(rbac.ResourceNames) != 1 || rbac.ResourceNames[0] != "checkout" {
		t.Errorf("RBAC must be scoped to the one deployment: %+v", rbac)
	}

	// A bare pod has no Deployment to fix: no plan, with a reason.
	rec := doBody(t, s, "POST", "/api/fix/plan", `{"kind":"Pod","namespace":"shop","name":"debug"}`, mutate)
	var none map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &none)
	if none["plan"] != nil || none["reason"] == "" {
		t.Errorf("bare pod: want no plan and a reason, got %s", rec.Body)
	}
}

func TestFixApplyIsGatedAndRunsOnce(t *testing.T) {
	ro := brokenShop(t, false)
	j := planFix(t, ro, `{"kind":"Deployment","namespace":"shop","name":"checkout"}`)
	if rec := doBody(t, ro, "POST", "/api/fix/"+j.ID+"/apply", ``, mutate); rec.Code != http.StatusForbidden {
		t.Errorf("read-only: want 403, got %d", rec.Code)
	}

	rw := brokenShop(t, true)
	j = planFix(t, rw, `{"kind":"Deployment","namespace":"shop","name":"checkout"}`)
	if rec := doBody(t, rw, "POST", "/api/fix/"+j.ID+"/apply", ``, map[string]string{"Content-Type": "application/json"}); rec.Code != http.StatusForbidden {
		t.Errorf("apply without CSRF header: want 403, got %d", rec.Code)
	}

	// Swap in a fake executor: the real one needs a live API server.
	done := make(chan struct{})
	rw.fixes.jobs[j.ID].run = func(job *fixJob) error {
		rw.fixes.mu.Lock()
		job.Events = append(job.Events, sandbox.Event{Kind: "done", OK: true, Message: "verified"})
		job.State = string(sandbox.OutcomeVerified)
		rw.fixes.mu.Unlock()
		close(done)
		return nil
	}
	if rec := doBody(t, rw, "POST", "/api/fix/"+j.ID+"/apply", ``, mutate); rec.Code != 200 {
		t.Fatalf("apply: %d %s", rec.Code, rec.Body)
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("fix never ran")
	}
	if rec := doBody(t, rw, "POST", "/api/fix/"+j.ID+"/apply", ``, mutate); rec.Code != http.StatusConflict {
		t.Errorf("second apply of the same plan: want 409, got %d", rec.Code)
	}
	var st fixJob
	_ = json.Unmarshal(do(t, rw, "GET", "/api/fix/"+j.ID, nil).Body.Bytes(), &st)
	if st.State != "verified" || len(st.Events) != 1 {
		t.Errorf("status: %+v", st)
	}
	if rec := doBody(t, rw, "POST", "/api/fix/nope/apply", ``, mutate); rec.Code != http.StatusNotFound {
		t.Errorf("unknown plan: want 404, got %d", rec.Code)
	}
}
