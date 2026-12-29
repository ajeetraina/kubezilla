package dashboard

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ajeetraina/kubezilla/internal/kube"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
)

const twoContexts = `apiVersion: v1
kind: Config
current-context: alpha
clusters:
- name: alpha
  cluster: {server: "https://alpha.example:6443"}
- name: beta
  cluster: {server: "https://beta.example:6443"}
users:
- name: dev
  user: {token: "do-not-leak"}
contexts:
- name: alpha
  context: {cluster: alpha, user: dev}
- name: beta
  context: {cluster: beta, user: dev, namespace: shop}
`

func fakeClients(podNS, podName string) *kube.Clients {
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: podNS, Name: podName}}
	return &kube.Clients{Typed: fake.NewSimpleClientset(pod), Dynamic: dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())}
}

func contextServer(t *testing.T) (*Server, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(path, []byte(twoContexts), 0o600); err != nil {
		t.Fatal(err)
	}
	s := New(fakeClients("a", "alpha-pod"), Options{
		Addr: "127.0.0.1:7878", EnableActions: true, Kubeconfig: path, Context: "alpha", SwitchContexts: true,
		NewClients: func(kubeconfig, name string) (*kube.Clients, error) {
			if kubeconfig != path {
				return nil, errors.New("wrong kubeconfig")
			}
			return fakeClients("b", name+"-pod"), nil
		},
	})
	return s, path
}

func post(t *testing.T, s *Server, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("POST", path, strings.NewReader(body))
	req.Host = "127.0.0.1:7878"
	req.Header.Set("X-KubeZilla", "1")
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

func TestContextsList(t *testing.T) {
	s, _ := contextServer(t)
	rec := do(t, s, "GET", "/api/contexts", nil)
	if rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), "do-not-leak") {
		t.Fatal("credentials leaked into the context list")
	}
	var resp struct {
		Current  string         `json:"current"`
		Contexts []kube.Context `json:"contexts"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp.Current != "alpha" || len(resp.Contexts) != 2 || resp.Contexts[1].Name != "beta" ||
		resp.Contexts[1].Server != "https://beta.example:6443" || resp.Contexts[1].Namespace != "shop" {
		t.Fatalf("unexpected: %+v", resp)
	}
}

func TestContextSwitch(t *testing.T) {
	s, path := contextServer(t)
	before, _ := os.ReadFile(path)

	// A plan compiled against the old cluster must not survive the switch.
	s.fixes.add(&fixJob{ID: "old", State: "planned"})

	if rec := do(t, s, "POST", "/api/contexts/switch", nil); rec.Code != http.StatusForbidden {
		t.Errorf("switch without CSRF header: %d", rec.Code)
	}
	if rec := post(t, s, "/api/contexts/switch", `{"name":"gamma"}`); rec.Code != http.StatusNotFound {
		t.Errorf("unknown context: %d", rec.Code)
	}
	if rec := post(t, s, "/api/contexts/switch", `{"name":"beta"}`); rec.Code != 200 {
		t.Fatalf("switch: %d %s", rec.Code, rec.Body)
	}

	var rows []PodRow
	_ = json.Unmarshal(do(t, s, "GET", "/api/pods", nil).Body.Bytes(), &rows)
	if len(rows) != 1 || rows[0].Name != "beta-pod" {
		t.Fatalf("pods after switch = %+v", rows)
	}
	var cfg map[string]any
	_ = json.Unmarshal(do(t, s, "GET", "/api/config", nil).Body.Bytes(), &cfg)
	if cfg["context"] != "beta" {
		t.Errorf("config context = %v", cfg["context"])
	}
	if _, ok := s.fixes.snapshot("old"); ok {
		t.Error("planned fix survived a context switch")
	}
	entries := s.audit.list()
	if len(entries) == 0 || entries[0].Action != "SwitchContext" || !strings.Contains(entries[0].Target, "beta") {
		t.Errorf("switch not audited: %+v", entries)
	}
	after, _ := os.ReadFile(path)
	if string(before) != string(after) {
		t.Error("the kubeconfig file was modified")
	}
}

func TestContextSwitchDisabled(t *testing.T) {
	s := testServer(t, true)
	if rec := post(t, s, "/api/contexts/switch", `{"name":"beta"}`); rec.Code != http.StatusForbidden {
		t.Errorf("switch when disabled: %d", rec.Code)
	}
	var resp map[string]any
	_ = json.Unmarshal(do(t, s, "GET", "/api/contexts", nil).Body.Bytes(), &resp)
	if resp["switchable"] != false {
		t.Errorf("contexts = %v", resp)
	}
}

func TestNewForContextDoesNotTouchCurrent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(path, []byte(twoContexts), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := kube.NewForContext(path, "beta")
	if err != nil {
		t.Fatal(err)
	}
	if c.Config.Host != "https://beta.example:6443" {
		t.Errorf("host = %s", c.Config.Host)
	}
	_, current, err := kube.ListContexts(path)
	if err != nil || current != "alpha" {
		t.Errorf("current-context changed: %q %v", current, err)
	}
}
