package dashboard

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ajeetraina/kubezilla/internal/kube"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	fakediscovery "k8s.io/client-go/discovery/fake"
	"k8s.io/client-go/kubernetes/fake"
)

func ptr[T any](v T) *T { return &v }

func testServer(t *testing.T, enableActions bool) *Server {
	t.Helper()

	crashing := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "payments", Name: "checkout-7f9"},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "checkout"}}},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
			ContainerStatuses: []corev1.ContainerStatus{{
				Name: "checkout", RestartCount: 7,
				State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
			}},
		},
	}
	sbxPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "agents", Name: "docker-sbx",
			OwnerReferences: []metav1.OwnerReference{{Kind: "Sandbox", Name: "docker-sbx", UID: "sb-uid"}},
		},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{Name: "sbx", SecurityContext: &corev1.SecurityContext{Privileged: ptr(true)}}},
			Volumes: []corev1.Volume{{Name: "kvm", VolumeSource: corev1.VolumeSource{
				HostPath: &corev1.HostPathVolumeSource{Path: "/dev/kvm"},
			}}},
		},
		Status: corev1.PodStatus{
			Phase:             corev1.PodRunning,
			ContainerStatuses: []corev1.ContainerStatus{{Name: "sbx", Ready: true, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}},
		},
	}
	typed := fake.NewSimpleClientset(crashing, sbxPod)
	typed.Discovery().(*fakediscovery.FakeDiscovery).Resources = []*metav1.APIResourceList{
		{GroupVersion: "agents.x-k8s.io/v1alpha1", APIResources: []metav1.APIResource{{Name: "sandboxes", Kind: "Sandbox", Namespaced: true}}},
	}

	sandbox := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "agents.x-k8s.io/v1alpha1",
		"kind":       "Sandbox",
		"metadata":   map[string]interface{}{"namespace": "agents", "name": "docker-sbx", "uid": "sb-uid"},
		"status": map[string]interface{}{
			"conditions": []interface{}{map[string]interface{}{"type": "Ready", "status": "True"}},
		},
	}}
	gvr := schema.GroupVersionResource{Group: "agents.x-k8s.io", Version: "v1alpha1", Resource: "sandboxes"}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{gvr: "SandboxList"})
	if _, err := dyn.Resource(gvr).Namespace("agents").Create(context.Background(), sandbox, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}

	return New(&kube.Clients{Typed: typed, Dynamic: dyn}, Options{Addr: "127.0.0.1:7878", EnableActions: enableActions})
}

func do(t *testing.T, s *Server, method, path string, hdr map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	req.Host = "127.0.0.1:7878"
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

func TestPods(t *testing.T) {
	rec := do(t, testServer(t, false), "GET", "/api/pods", nil)
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var rows []PodRow
	if err := json.Unmarshal(rec.Body.Bytes(), &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("want 2 pods, got %d", len(rows))
	}
	byName := map[string]PodRow{}
	for _, r := range rows {
		byName[r.Name] = r
	}
	if c := byName["checkout-7f9"]; c.Status != "CrashLoopBackOff" || c.Health != "bad" || c.Restarts != 7 || c.Isolation != "runc" {
		t.Errorf("checkout row wrong: %+v", c)
	}
	if s := byName["docker-sbx"]; s.Sandbox != "docker-sbx" || !s.Privileged || s.Isolation != "KVM microVMs" || s.Health != "ok" {
		t.Errorf("sandbox pod row wrong: %+v", s)
	}
}

func TestAgents(t *testing.T) {
	rec := do(t, testServer(t, false), "GET", "/api/agents", nil)
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var v AgentsView
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if !v.API.Installed || v.API.CoreVersion != "v1alpha1" {
		t.Fatalf("agent API not discovered: %+v", v.API)
	}
	if len(v.Sandboxes) != 1 {
		t.Fatalf("want 1 sandbox, got %d (errors: %v)", len(v.Sandboxes), v.Errors)
	}
	sb := v.Sandboxes[0]
	if sb.Ready != "True" || sb.Pod == nil || sb.Pod.Name != "docker-sbx" || !sb.Privileged || len(sb.Warnings) == 0 {
		t.Errorf("sandbox row wrong: %+v", sb)
	}
}

func TestDeleteRequiresHeaderAndOptIn(t *testing.T) {
	ro := testServer(t, false)
	if rec := do(t, ro, "POST", "/api/pods/payments/checkout-7f9/delete", nil); rec.Code != http.StatusForbidden {
		t.Errorf("POST without X-KubeZilla header: want 403, got %d", rec.Code)
	}
	if rec := do(t, ro, "POST", "/api/pods/payments/checkout-7f9/delete", map[string]string{"X-KubeZilla": "1"}); rec.Code != http.StatusForbidden {
		t.Errorf("read-only mode: want 403, got %d", rec.Code)
	}
	if rec := do(t, ro, "POST", "/api/pods/payments/checkout-7f9/delete", map[string]string{"X-KubeZilla": "1", "Origin": "https://evil.example"}); rec.Code != http.StatusForbidden {
		t.Errorf("cross-origin: want 403, got %d", rec.Code)
	}

	rw := testServer(t, true)
	rec := do(t, rw, "POST", "/api/pods/payments/checkout-7f9/delete", map[string]string{"X-KubeZilla": "1", "Origin": "http://127.0.0.1:7878"})
	if rec.Code != 200 {
		t.Fatalf("delete: want 200, got %d: %s", rec.Code, rec.Body)
	}
	audit := rw.audit.list()
	if len(audit) != 1 || audit[0].Action != "DeletePod" || audit[0].Result != "ok" {
		t.Errorf("audit not recorded: %+v", audit)
	}
}

func TestRejectsForeignHostOnLoopback(t *testing.T) {
	s := testServer(t, false)
	req := httptest.NewRequest("GET", "/api/pods", nil)
	req.Host = "attacker.example:7878"
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Errorf("DNS-rebinding host: want 403, got %d", rec.Code)
	}
}

func TestServesUI(t *testing.T) {
	rec := do(t, testServer(t, false), "GET", "/", nil)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "KubeZilla Dashboard") {
		t.Errorf("index not served: %d", rec.Code)
	}
	if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'self'") {
		t.Errorf("missing CSP, got %q", csp)
	}
}
