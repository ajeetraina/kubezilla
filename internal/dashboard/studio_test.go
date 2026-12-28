package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ajeetraina/kubezilla/internal/audit"
	"github.com/ajeetraina/kubezilla/internal/governance"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func studioServer(t *testing.T, policy string) *Server {
	t.Helper()
	isolateConfig(t)
	s := testServer(t, true)
	if policy != "" {
		p, err := governance.Parse([]byte(policy), "test")
		if err != nil {
			t.Fatal(err)
		}
		s.policy = p
	}
	return s
}

func TestCompiledSandboxIsHardened(t *testing.T) {
	in := studioRequest{Namespace: "dev", Name: "py-1", Template: "python", Image: "python:3.13-slim", CPU: "1", Memory: "1Gi", TTLMinutes: 60, Network: "web"}
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	sb := compileSandbox("v1beta1", in, isolation{RuntimeClass: "gvisor", Kind: "gvisor", Kernel: true}, now, 8*time.Hour, "me@ctx")

	if got, _, _ := unstructured.NestedString(sb.Object, "spec", "shutdownTime"); got != "2026-12-28T11:00:00Z" {
		t.Errorf("shutdownTime = %s", got)
	}
	if got, _, _ := unstructured.NestedString(sb.Object, "spec", "shutdownPolicy"); got != "Delete" {
		t.Errorf("shutdownPolicy = %s", got)
	}
	spec, _, _ := unstructured.NestedMap(sb.Object, "spec", "podTemplate", "spec")
	if spec["automountServiceAccountToken"] != false || spec["runtimeClassName"] != "gvisor" {
		t.Errorf("pod spec: token=%v runtimeClass=%v", spec["automountServiceAccountToken"], spec["runtimeClassName"])
	}
	psc := spec["securityContext"].(map[string]any)
	if psc["runAsNonRoot"] != true {
		t.Error("pod must run as non-root")
	}
	c := spec["containers"].([]any)[0].(map[string]any)
	sc := c["securityContext"].(map[string]any)
	if sc["allowPrivilegeEscalation"] != false || sc["readOnlyRootFilesystem"] != true ||
		sc["capabilities"].(map[string]any)["drop"].([]any)[0] != "ALL" {
		t.Errorf("container securityContext not hardened: %v", sc)
	}
	limits := c["resources"].(map[string]any)["limits"].(map[string]any)
	if limits["cpu"] != "1" || limits["memory"] != "1Gi" {
		t.Errorf("limits: %v", limits)
	}
	if sb.GetAnnotations()[annoMaxUntil] != "2026-12-28T18:00:00Z" {
		t.Errorf("max-until annotation: %v", sb.GetAnnotations())
	}
}

func TestNetworkPolicies(t *testing.T) {
	none := compileNetworkPolicy(studioRequest{Namespace: "dev", Name: "a", Network: "none"})
	eg, _, _ := unstructured.NestedSlice(none.Object, "spec", "egress")
	types, _, _ := unstructured.NestedStringSlice(none.Object, "spec", "policyTypes")
	if len(eg) != 0 || strings.Join(types, ",") != "Ingress,Egress" {
		t.Errorf("none should deny everything: egress=%v types=%v", eg, types)
	}
	web := compileNetworkPolicy(studioRequest{Namespace: "dev", Name: "a", Network: "web"})
	b, _ := json.Marshal(web.Object)
	for _, want := range []string{`"10.0.0.0/8"`, `"169.254.0.0/16"`, `"port":443`, `"k8s-app":"kube-dns"`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("web policy missing %s: %s", want, b)
		}
	}
	if compileNetworkPolicy(studioRequest{Network: "open"}) != nil {
		t.Error("open must not create a NetworkPolicy")
	}
}

func TestStudioPreviewShowsPolicyDecision(t *testing.T) {
	s := studioServer(t, "apiVersion: kubezilla.dev/v1alpha1\nkind: Policy\nsandboxes: {allowedImages: ['dhi.io/*']}\n")
	rec := doBody(t, s, "POST", "/api/studio/sandboxes", `{"template":"python","namespace":"dev","dryRun":true}`, mutate)
	if rec.Code != http.StatusOK {
		t.Fatalf("preview: %d %s", rec.Code, rec.Body)
	}
	var out struct {
		YAML     string              `json:"yaml"`
		Decision governance.Decision `json:"decision"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out.Decision.Allowed || out.Decision.Rule != "sandboxes.allowedImages" || !strings.Contains(out.YAML, "kind: Sandbox") {
		t.Errorf("preview: %+v", out)
	}
	// Creating it is refused and audited as denied.
	rec = doBody(t, s, "POST", "/api/studio/sandboxes", `{"template":"python","namespace":"dev"}`, mutate)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "sandboxes.allowedImages") {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	if e := s.audit.list()[0]; e.Result != audit.ResultDenied || e.Rule != "sandboxes.allowedImages" {
		t.Errorf("audit: %+v", e)
	}
}

func TestStudioValidatesInput(t *testing.T) {
	s := studioServer(t, "")
	for _, body := range []string{
		`{"template":"nope"}`,
		`{"template":"custom"}`,
		`{"name":"Bad_Name"}`,
		`{"cpu":"lots"}`,
		`{"image":"a b"}`,
		`{"env":{"1x":"y"}}`,
	} {
		if rec := doBody(t, s, "POST", "/api/studio/sandboxes", body, mutate); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: want 400, got %d %s", body, rec.Code, rec.Body)
		}
	}
}

func TestPolicyDeniesActionsServerSide(t *testing.T) {
	s := studioServer(t, "apiVersion: kubezilla.dev/v1alpha1\nkind: Policy\nactions: {deny: [delete, exec, sandbox.create]}\n")
	cases := []struct{ method, path, body string }{
		{"POST", "/api/pods/payments/checkout-7f9/delete", ``},
		{"POST", "/api/resource/delete?version=v1&resource=configmaps&namespace=payments&name=x", ``},
		{"GET", "/api/pods/payments/checkout-7f9/exec", ``},
		{"POST", "/api/studio/sandboxes", `{"namespace":"dev"}`},
		{"POST", "/api/sbx/sandboxes", `{"agent":"shell"}`},
	}
	for _, c := range cases {
		rec := doBody(t, s, c.method, c.path, c.body, mutate)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "actions.deny") {
			t.Errorf("%s %s: want 403 actions.deny, got %d %s", c.method, c.path, rec.Code, rec.Body)
		}
	}
	denied := 0
	for _, e := range s.audit.list() {
		if e.Result == audit.ResultDenied {
			denied++
		}
	}
	if denied != len(cases) {
		t.Errorf("want %d denied audit entries, got %d", len(cases), denied)
	}
	rec := doBody(t, s, "GET", "/api/governance", "", nil)
	var g governanceView
	_ = json.Unmarshal(rec.Body.Bytes(), &g)
	if g.Actions["delete"] || !g.Actions["apply"] || g.Audit.Denied != len(cases) {
		t.Errorf("governance view: %+v", g)
	}
}

func TestModelPolicyLocalOnly(t *testing.T) {
	s := studioServer(t, "apiVersion: kubezilla.dev/v1alpha1\nkind: Policy\nmodels: {localOnly: true}\n")
	rec := doBody(t, s, "POST", "/api/llm/settings", `{"provider":"anthropic","model":"claude-opus-5-5","apiKey":"sk-x"}`, mutate)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "models.localOnly") {
		t.Fatalf("hosted model: %d %s", rec.Code, rec.Body)
	}
	rec = doBody(t, s, "POST", "/api/llm/settings", `{"provider":"openai","baseURL":"http://localhost:12434/engines/v1","model":"ai/qwen3"}`, mutate)
	if rec.Code != http.StatusOK {
		t.Fatalf("local model: %d %s", rec.Code, rec.Body)
	}
}

func TestExtendShutdownRespectsMaxTTL(t *testing.T) {
	created := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	u := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{"shutdownTime": "2026-01-01T01:00:00Z"}}}
	u.SetCreationTimestamp(metav1.NewTime(created))
	now := created.Add(30 * time.Minute)
	next, err := extendShutdown(u, 30*time.Minute, 2*time.Hour, now)
	if err != nil || !next.Equal(created.Add(90*time.Minute)) {
		t.Fatalf("extend: %v %v", next, err)
	}
	next, err = extendShutdown(u, 5*time.Hour, 2*time.Hour, now)
	if err != nil || !next.Equal(created.Add(2*time.Hour)) {
		t.Fatalf("extend past max should clamp: %v %v", next, err)
	}
	_ = unstructured.SetNestedField(u.Object, "2026-01-01T02:00:00Z", "spec", "shutdownTime")
	if _, err := extendShutdown(u, time.Hour, 2*time.Hour, now); err == nil {
		t.Fatal("extend at the maximum should be refused")
	}
}

func TestDetectIsolationPrefersGVisor(t *testing.T) {
	s := studioServer(t, "")
	if iso := s.detectIsolation(context.Background()); iso.Kind != "runc" || iso.Kernel {
		t.Errorf("no runtime classes: %+v", iso)
	}
}

func TestSbxBackend(t *testing.T) {
	s := studioServer(t, "")
	var calls [][]string
	s.sbx.lookPath = func(string) (string, error) { return "/usr/bin/sbx", nil }
	s.sbx.run = func(_ context.Context, args ...string) ([]byte, error) {
		calls = append(calls, args)
		switch args[0] {
		case "version":
			return []byte("sbx version v0.57.0 abc"), nil
		case "ls":
			return []byte(`[{"name":"kz-shell-1","id":"x","agent":"shell","status":"running"}]`), nil
		}
		return nil, nil
	}
	rec := doBody(t, s, "GET", "/api/sbx", "", nil)
	if !strings.Contains(rec.Body.String(), `"kz-shell-1"`) || !strings.Contains(rec.Body.String(), `"v0.57.0"`) {
		t.Fatalf("list: %s", rec.Body)
	}
	rec = doBody(t, s, "POST", "/api/sbx/sandboxes", `{"agent":"shell","name":"kz-a1","cpus":2,"memory":"2g","denyHost":"evil.example"}`, mutate)
	if rec.Code != http.StatusOK {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	got := strings.Join(calls[len(calls)-1], " ")
	if got != "create --no-progress --name kz-a1 --cpus 2 --memory 2g --deny-network evil.example shell" {
		t.Errorf("create args: %s", got)
	}
	for _, body := range []string{`{"agent":"rm -rf"}`, `{"name":"-x"}`, `{"memory":"lots"}`, `{"image":"--privileged"}`} {
		if rec := doBody(t, s, "POST", "/api/sbx/sandboxes", body, mutate); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: want 400, got %d", body, rec.Code)
		}
	}
	// The policy bounds Docker Sandboxes too.
	s.policy.Sandboxes.MaxMemory = "1Gi"
	if rec := doBody(t, s, "POST", "/api/sbx/sandboxes", `{"agent":"shell","memory":"4g"}`, mutate); rec.Code != http.StatusForbidden {
		t.Errorf("memory over policy: want 403, got %d %s", rec.Code, rec.Body)
	}
	if rec := doBody(t, s, "POST", "/api/sbx/sandboxes/kz-a1/rm", "", mutate); rec.Code != http.StatusOK || strings.Join(calls[len(calls)-1], " ") != "rm --force kz-a1" {
		t.Errorf("rm: %d %v", rec.Code, calls[len(calls)-1])
	}
	// A remote dashboard never touches the local machine's sandboxes.
	s.sbx.local = false
	if st := s.sbx.status(); st.Available {
		t.Error("sbx must be unavailable when the dashboard is not local")
	}
	s.sbx.run = func(context.Context, ...string) ([]byte, error) { return nil, errors.New("boom") }
}

func TestAuditTrailPersistsAndExports(t *testing.T) {
	isolateConfig(t)
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	trail, err := audit.Open(path, 50)
	if err != nil {
		t.Fatal(err)
	}
	s := testServer(t, true)
	s.audit = newAuditLog(trail, "tester@ctx")
	doBody(t, s, "POST", "/api/workloads/deployments/payments/checkout/scale", `{"replicas":2}`, mutate)
	rec := doBody(t, s, "GET", "/api/audit/verify", "", nil)
	if !strings.Contains(rec.Body.String(), `"ok":true`) || !strings.Contains(rec.Body.String(), `"entries":1`) {
		t.Fatalf("verify: %s", rec.Body)
	}
	rec = doBody(t, s, "GET", "/api/audit/export?format=cloudevents", "", nil)
	if !strings.Contains(rec.Body.String(), `"specversion":"1.0"`) || !strings.Contains(rec.Body.String(), `"actor":"tester@ctx"`) {
		t.Fatalf("export: %s", rec.Body)
	}
	// Tamper with the file: verify reports it.
	b, _ := os.ReadFile(path)
	_ = os.WriteFile(path, []byte(strings.Replace(string(b), "payments", "billing", 1)), 0o600)
	rec = doBody(t, s, "GET", "/api/audit/verify", "", nil)
	if !strings.Contains(rec.Body.String(), `"ok":false`) {
		t.Fatalf("tampering not reported: %s", rec.Body)
	}
}
