package dashboard

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ajeetraina/kubezilla/internal/kube"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
)

var mutate = map[string]string{"X-KubeZilla": "1", "Content-Type": "application/json"}

func doBody(t *testing.T, s *Server, method, path, body string, hdr map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Host = "127.0.0.1:7878"
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

func isolateConfig(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	return home
}

func TestReadOnlyBlocksEveryChange(t *testing.T) {
	isolateConfig(t)
	s := testServer(t, false)
	cases := []struct{ method, path, body string }{
		{"POST", "/api/apply", `{"yaml":"apiVersion: v1\nkind: Namespace\nmetadata: {name: x}\n"}`},
		{"POST", "/api/workloads/deployments/payments/checkout/scale", `{"replicas":3}`},
		{"POST", "/api/workloads/deployments/payments/checkout/restart", ``},
		{"POST", "/api/namespaces", `{"name":"x"}`},
		{"POST", "/api/resource/delete?version=v1&resource=configmaps&namespace=payments&name=x", ``},
		{"GET", "/api/pods/payments/checkout-7f9/exec", ``},
	}
	for _, c := range cases {
		if rec := doBody(t, s, c.method, c.path, c.body, mutate); rec.Code != http.StatusForbidden {
			t.Errorf("%s %s in read-only mode: want 403, got %d: %s", c.method, c.path, rec.Code, rec.Body)
		}
	}
}

func TestStateChangesNeedCSRFHeader(t *testing.T) {
	isolateConfig(t)
	s := testServer(t, true)
	for _, path := range []string{"/api/apply", "/api/llm/settings", "/api/chat", "/api/workloads/deployments/a/b/scale"} {
		if rec := doBody(t, s, "POST", path, `{}`, map[string]string{"Content-Type": "application/json"}); rec.Code != http.StatusForbidden {
			t.Errorf("POST %s without X-KubeZilla: want 403, got %d", path, rec.Code)
		}
	}
}

func TestLLMSettingsNeverEchoTheKey(t *testing.T) {
	home := isolateConfig(t)
	s := testServer(t, true)
	body := `{"preset":"openai","provider":"openai","baseURL":"https://api.openai.com/v1","model":"gpt-4.1","apiKey":"sk-supersecret-1234"}`
	rec := doBody(t, s, "POST", "/api/llm/settings", body, mutate)
	if rec.Code != 200 {
		t.Fatalf("save: %d %s", rec.Code, rec.Body)
	}
	get := do(t, s, "GET", "/api/llm/settings", nil)
	if strings.Contains(get.Body.String(), "supersecret") || strings.Contains(rec.Body.String(), "supersecret") {
		t.Fatalf("API key leaked: %s", get.Body)
	}
	if !strings.Contains(get.Body.String(), "1234") {
		t.Errorf("expected a masked hint ending in 1234: %s", get.Body)
	}

	// Saving again without a key keeps the stored one.
	doBody(t, s, "POST", "/api/llm/settings", strings.Replace(body, `"apiKey":"sk-supersecret-1234"`, `"apiKey":""`, 1), mutate)
	if got := s.llm.get().APIKey; got != "sk-supersecret-1234" {
		t.Errorf("key not kept, got %q", got)
	}

	// Not remembered: nothing written to disk.
	var found []string
	_ = filepath.Walk(home, func(p string, _ os.FileInfo, _ error) error {
		if strings.HasSuffix(p, "dashboard-llm.json") {
			found = append(found, p)
		}
		return nil
	})
	if len(found) != 0 {
		t.Errorf("settings persisted without remember: %v", found)
	}
}

func TestPodSnapshotRedactsSecrets(t *testing.T) {
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "api"},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{
			Name: "api",
			Env: []corev1.EnvVar{
				{Name: "DB_PASSWORD", Value: "hunter2"},
				{Name: "STRIPE_API_KEY", Value: "sk_live_abc"},
				{Name: "LOG_LEVEL", Value: "debug"},
			},
		}}},
	}
	s := New(&kube.Clients{Typed: fake.NewSimpleClientset(pod), Dynamic: dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())}, Options{Addr: "127.0.0.1:7878"})
	snap, err := s.podSnapshot(context.Background(), "shop", "api")
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"hunter2", "sk_live_abc"} {
		if strings.Contains(snap, secret) {
			t.Errorf("snapshot leaks %q", secret)
		}
	}
	if !strings.Contains(snap, "debug") {
		t.Error("non-secret env value should stay visible")
	}
}

func TestDecodeDocs(t *testing.T) {
	objs, err := decodeDocs("apiVersion: v1\nkind: ConfigMap\nmetadata: {name: a}\n---\n# comment only\n---\napiVersion: v1\nkind: List\nitems:\n- {apiVersion: v1, kind: Secret, metadata: {name: b}}\n- {apiVersion: v1, kind: Service, metadata: {name: c}}\n")
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, o := range objs {
		kinds = append(kinds, o.GetKind())
	}
	if strings.Join(kinds, ",") != "ConfigMap,Secret,Service" {
		t.Errorf("got %v", kinds)
	}
	if _, err := decodeDocs("metadata: {name: x}\n"); err == nil {
		t.Error("want error for a document without apiVersion/kind")
	}
}

func TestTopologyCollapsesReplicaSets(t *testing.T) {
	ctrl := true
	dep := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "web", UID: "d1"}}
	rs := &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "web-abc", UID: "r1",
		OwnerReferences: []metav1.OwnerReference{{Kind: "Deployment", Name: "web", UID: "d1", Controller: &ctrl}}}}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "web-abc-1", Labels: map[string]string{"app": "web"},
			OwnerReferences: []metav1.OwnerReference{{Kind: "ReplicaSet", Name: "web-abc", UID: "r1", Controller: &ctrl}}},
		Spec:   corev1.PodSpec{NodeName: "node-1", Containers: []corev1.Container{{Name: "web"}}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}
	mirror := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "kube-system", Name: "etcd-node-1",
			OwnerReferences: []metav1.OwnerReference{{Kind: "Node", Name: "node-1", Controller: &ctrl}}},
		Spec: corev1.PodSpec{NodeName: "node-1", Containers: []corev1.Container{{Name: "etcd"}}},
	}
	svc := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "web"}, Spec: corev1.ServiceSpec{Selector: map[string]string{"app": "web"}}}
	s := New(&kube.Clients{Typed: fake.NewSimpleClientset(dep, rs, pod, mirror, svc), Dynamic: dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())}, Options{Addr: "127.0.0.1:7878"})

	rec := do(t, s, "GET", "/api/topology", nil)
	var g struct {
		Nodes []TopoNode `json:"nodes"`
		Edges []TopoEdge `json:"edges"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &g); err != nil {
		t.Fatal(err)
	}
	edges := map[string]bool{}
	for _, e := range g.Edges {
		edges[e.From+" -> "+e.To] = true
	}
	for _, want := range []string{
		"Service/shop/web -> Deployment/shop/web",
		"Deployment/shop/web -> Pod/shop/web-abc-1",
		"Pod/shop/web-abc-1 -> Node//node-1",
	} {
		if !edges[want] {
			t.Errorf("missing edge %s; have %v", want, edges)
		}
	}
	for _, n := range g.Nodes {
		if n.Layer == 2 && n.Kind == "Node" {
			t.Errorf("a Node was drawn as a workload (static pod owner): %+v", n)
		}
	}
}
