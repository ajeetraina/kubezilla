package mcpserver

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ajeetraina/kubezilla/internal/llm"
	"github.com/ajeetraina/kubezilla/internal/planstore"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
)

const ns = "shop"

// brokenRollout is a Deployment whose latest revision points at an image that
// cannot be pulled, with a healthy previous revision to roll back to.
func brokenRollout() []runtime.Object {
	labels := map[string]string{"app": "web"}
	ctrl := true
	owner := []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "Deployment", Name: "web", UID: "dep-uid", Controller: &ctrl}}
	rs := func(name, rev, image string) *appsv1.ReplicaSet {
		return &appsv1.ReplicaSet{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: labels, OwnerReferences: owner,
				Annotations: map[string]string{"deployment.kubernetes.io/revision": rev}},
			Spec: appsv1.ReplicaSetSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "web", Image: image}}}}},
		}
	}
	replicas := int32(1)
	return []runtime.Object{
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: ns, UID: "dep-uid"},
			Spec: appsv1.DeploymentSpec{
				Replicas: &replicas,
				Selector: &metav1.LabelSelector{MatchLabels: labels},
				Template: corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: labels},
					Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "web", Image: "nginx:1.27-doesnotexist"}}}},
			},
		},
		rs("web-old", "1", "nginx:1.27"),
		rs("web-new", "2", "nginx:1.27-doesnotexist"),
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "web-new-abcde", Namespace: ns, Labels: labels,
				OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "web-new", Controller: &ctrl}}},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "web", Image: "nginx:1.27-doesnotexist"}}},
			Status: corev1.PodStatus{Phase: corev1.PodPending, ContainerStatuses: []corev1.ContainerStatus{{
				Name: "web", Image: "nginx:1.27-doesnotexist",
				State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff", Message: "manifest unknown"}},
			}}},
		},
	}
}

// The fake serves both Agent Sandbox versions; the newest (v1beta1) wins.
var (
	sandboxGVR      = schema.GroupVersionResource{Group: "agents.x-k8s.io", Version: "v1beta1", Resource: "sandboxes"}
	sandboxAlphaGVR = schema.GroupVersionResource{Group: "agents.x-k8s.io", Version: "v1alpha1", Resource: "sandboxes"}
)

func fakeDynamic(t *testing.T, objs ...*unstructured.Unstructured) *dynamicfake.FakeDynamicClient {
	t.Helper()
	d := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		sandboxGVR:      "SandboxList",
		sandboxAlphaGVR: "SandboxList",
	})
	for _, o := range objs {
		if _, err := d.Resource(sandboxGVR).Namespace(o.GetNamespace()).Create(context.Background(), o, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	return d
}

type harness struct {
	session *mcp.ClientSession
	plans   *planstore.Store
	audit   string
}

func newHarness(t *testing.T, guard Guard, dynObjs ...*unstructured.Unstructured) *harness {
	t.Helper()
	dir := t.TempDir()
	plans, err := planstore.Open(filepath.Join(dir, "plans"))
	if err != nil {
		t.Fatal(err)
	}
	auditPath := filepath.Join(dir, "mcp-audit.jsonl")
	audit, err := NewAuditor(auditPath)
	if err != nil {
		t.Fatal(err)
	}
	srv := New(Deps{
		Typed:       fake.NewClientset(brokenRollout()...),
		Dynamic:     fakeDynamic(t, dynObjs...),
		NewProvider: func() (llm.Provider, error) { return llm.NewMock(), nil },
		Plans:       plans,
		Audit:       audit,
		Guard:       guard,
	})
	ctx := context.Background()
	st, ct := mcp.NewInMemoryTransports()
	ss, err := srv.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "v0"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return &harness{session: cs, plans: plans, audit: auditPath}
}

// call invokes a tool and decodes its structured output into out.
func (h *harness) call(t *testing.T, tool string, args map[string]any, out any) *mcp.CallToolResult {
	t.Helper()
	res, err := h.session.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", tool, err)
	}
	if out != nil && !res.IsError {
		b, _ := json.Marshal(res.StructuredContent)
		if err := json.Unmarshal(b, out); err != nil {
			t.Fatalf("%s: decode %s: %v", tool, b, err)
		}
	}
	return res
}

func (h *harness) auditEntries(t *testing.T) []AuditEntry {
	t.Helper()
	f, err := os.Open(h.audit)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	var out []AuditEntry
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var e AuditEntry
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			t.Fatalf("bad audit line %q: %v", sc.Text(), err)
		}
		out = append(out, e)
	}
	return out
}

func TestToolsAreReadOrProposeOnly(t *testing.T) {
	h := newHarness(t, nil)
	res, err := h.session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, tool := range res.Tools {
		got[tool.Name] = true
		if tool.Name != "propose_fix" && (tool.Annotations == nil || !tool.Annotations.ReadOnlyHint) {
			t.Errorf("%s must be annotated read-only", tool.Name)
		}
		if strings.Contains(tool.Name, "apply") {
			t.Errorf("no tool may apply a fix, found %s", tool.Name)
		}
	}
	for _, want := range []string{"list_findings", "diagnose", "pod_logs", "list_sandboxes", "propose_fix"} {
		if !got[want] {
			t.Errorf("missing tool %s", want)
		}
	}
	if len(got) != 5 {
		t.Errorf("want exactly 5 tools, got %v", got)
	}
}

func TestListFindings(t *testing.T) {
	h := newHarness(t, nil)
	var out ListFindingsOutput
	h.call(t, "list_findings", map[string]any{"namespace": ns}, &out)
	if out.Count == 0 || out.Findings[0].Reason != "ImagePullBackOff" || out.Findings[0].Resource.Name != "web-new-abcde" {
		t.Fatalf("want the ImagePullBackOff pod, got %+v", out)
	}
	// Another namespace is empty, not an error.
	var empty ListFindingsOutput
	h.call(t, "list_findings", map[string]any{"namespace": "nothing-here"}, &empty)
	if empty.Count != 0 || empty.Findings == nil {
		t.Fatalf("want an empty list, got %+v", empty)
	}
}

func TestDiagnose(t *testing.T) {
	h := newHarness(t, nil)
	var out DiagnoseOutput
	h.call(t, "diagnose", map[string]any{"kind": "Deployment", "namespace": ns, "name": "web"}, &out)
	if len(out.Findings) == 0 || out.Model != "mock" || out.Summary == "" {
		t.Fatalf("want findings for the deployment's pod and a model diagnosis, got %+v", out)
	}
	var healthy DiagnoseOutput
	h.call(t, "diagnose", map[string]any{"kind": "Pod", "namespace": ns, "name": "other"}, &healthy)
	if len(healthy.Findings) != 0 || !strings.Contains(healthy.Summary, "No problems") {
		t.Fatalf("an unrelated pod should be healthy, got %+v", healthy)
	}
	if res := h.call(t, "diagnose", map[string]any{"kind": "Secret", "namespace": ns, "name": "x"}, nil); !res.IsError {
		t.Error("unsupported kinds must be a tool error")
	}
}

func TestPodLogs(t *testing.T) {
	h := newHarness(t, nil)
	var out PodLogsOutput
	h.call(t, "pod_logs", map[string]any{"namespace": ns, "name": "web-new-abcde", "tail": 5000, "previous": true}, &out)
	if out.Logs == "" || out.Pod != ns+"/web-new-abcde" || out.Truncated {
		t.Fatalf("unexpected logs output %+v", out)
	}
	if res := h.call(t, "pod_logs", map[string]any{"namespace": ns}, nil); !res.IsError {
		t.Error("missing pod name must be a tool error")
	}
}

func TestListSandboxes(t *testing.T) {
	sb := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "agents.x-k8s.io/v1beta1", "kind": "Sandbox",
		"metadata": map[string]any{"name": "coder", "namespace": ns},
		"spec":     map[string]any{"podTemplate": map[string]any{"spec": map[string]any{"runtimeClassName": "gvisor"}}},
		"status":   map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": "True", "reason": "PodReady"}}},
	}}
	h := newHarness(t, nil, sb)
	var out ListSandboxesOutput
	h.call(t, "list_sandboxes", map[string]any{}, &out)
	if !out.Installed || len(out.Sandboxes) != 1 {
		t.Fatalf("want one sandbox, got %+v", out)
	}
	if s := out.Sandboxes[0]; s.Name != "coder" || s.Ready != "True" || s.RuntimeClass != "gvisor" {
		t.Errorf("unexpected sandbox row %+v", s)
	}
}

func TestProposeFixStoresButNeverApplies(t *testing.T) {
	h := newHarness(t, nil)
	var out ProposeFixOutput
	h.call(t, "propose_fix", map[string]any{"kind": "Pod", "namespace": ns, "name": "web-new-abcde"}, &out)
	if !out.Proposed || out.PlanID == "" || out.Strategy != "image-pull-rollback" || out.Deployment != "web" {
		t.Fatalf("want an image-pull-rollback plan, got %+v", out)
	}
	if out.ApplyCommand != "kz fix apply "+out.PlanID || out.Risk != "low" || len(out.RequiredRBAC) != 1 || out.ExpiresAt == nil {
		t.Errorf("plan output incomplete: %+v", out)
	}
	if a := out.Actions[0]; !strings.Contains(a.Patch, "nginx:1.27\"") || !strings.Contains(a.Rollback.Patch, "doesnotexist") {
		t.Errorf("want rollback to nginx:1.27 with the reverse as rollback, got %+v", a)
	}
	rec, err := h.plans.Get(out.PlanID)
	if err != nil || rec.Plan.Summary != out.Summary || rec.Source != "mcp" {
		t.Fatalf("plan should be stored for kz fix apply: %v %+v", err, rec)
	}

	// No plan for a workload with no matching strategy — a reason, not an error.
	var none ProposeFixOutput
	h.call(t, "propose_fix", map[string]any{"kind": "Deployment", "namespace": ns, "name": "missing"}, &none)
	if none.Proposed {
		t.Errorf("a missing deployment cannot be fixed: %+v", none)
	}

	entries := h.auditEntries(t)
	last := entries[len(entries)-2]
	if last.Tool != "propose_fix" || last.Status != "ok" || last.PlanID != out.PlanID || last.Args["name"] != "web-new-abcde" {
		t.Errorf("propose_fix audit entry wrong: %+v", last)
	}
}

func TestGuardDeniesAndAudits(t *testing.T) {
	guard := GuardFunc(func(tool string, args map[string]any) error {
		if tool == "propose_fix" || args["namespace"] == "kube-system" {
			return errors.New("not in the allowed set")
		}
		return nil
	})
	h := newHarness(t, guard)
	res := h.call(t, "propose_fix", map[string]any{"kind": "Pod", "namespace": ns, "name": "web-new-abcde"}, nil)
	if !res.IsError {
		t.Fatal("guard should refuse propose_fix")
	}
	if res := h.call(t, "list_findings", map[string]any{"namespace": "kube-system"}, nil); !res.IsError {
		t.Fatal("guard should refuse kube-system")
	}
	h.call(t, "list_findings", map[string]any{"namespace": ns}, nil)
	if plans, _ := h.plans.List(); len(plans) != 0 {
		t.Errorf("a denied propose_fix must not store a plan, got %d", len(plans))
	}

	entries := h.auditEntries(t)
	if len(entries) != 3 {
		t.Fatalf("want 3 audit entries, got %d", len(entries))
	}
	if entries[0].Status != "denied" || entries[1].Status != "denied" || entries[2].Status != "ok" {
		t.Errorf("statuses: %s %s %s", entries[0].Status, entries[1].Status, entries[2].Status)
	}
}

func TestAuditRedactsSecrets(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.jsonl")
	a, _ := NewAuditor(path)
	if err := a.Record(AuditEntry{Tool: "x", Status: "ok", Args: map[string]any{"apiToken": "s3cr3t", "namespace": "shop"}}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	if strings.Contains(string(b), "s3cr3t") || !strings.Contains(string(b), "shop") {
		t.Errorf("audit should redact credentials: %s", b)
	}
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
		t.Errorf("audit log should be 0600, got %v", st.Mode().Perm())
	}
}

func TestHTTPHostAndOriginChecks(t *testing.T) {
	h := HTTPHandler(New(Deps{Typed: fake.NewClientset()}), true)
	for _, tc := range []struct {
		host, origin string
		want         int
	}{
		{"evil.example:7979", "", http.StatusForbidden},
		{"127.0.0.1:7979", "http://evil.example", http.StatusForbidden},
	} {
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("{}"))
		req.Host = tc.host
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Errorf("host=%s origin=%s: got %d, want %d", tc.host, tc.origin, rec.Code, tc.want)
		}
	}
}

func TestHTTPRoundTrip(t *testing.T) {
	srv := httptest.NewServer(HTTPHandler(New(Deps{Typed: fake.NewClientset(brokenRollout()...)}), true))
	defer srv.Close()
	ctx := context.Background()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "v0"}, nil).
		Connect(ctx, &mcp.StreamableClientTransport{Endpoint: srv.URL}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cs.Close() }()
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "list_findings", Arguments: map[string]any{"namespace": ns}})
	if err != nil || res.IsError {
		t.Fatalf("list_findings over HTTP: %v %+v", err, res)
	}
}

func TestServeHTTPRefusesRemoteByDefault(t *testing.T) {
	err := ServeHTTP(context.Background(), New(Deps{}), "0.0.0.0:0", false)
	if err == nil || !strings.Contains(err.Error(), "allow-remote") {
		t.Fatalf("want a refusal mentioning --allow-remote, got %v", err)
	}
}

func TestIsLoopback(t *testing.T) {
	for addr, want := range map[string]bool{"127.0.0.1:7979": true, "localhost:1": true, "[::1]:7979": true, "0.0.0.0:7979": false, ":7979": false} {
		if got := IsLoopback(addr); got != want {
			t.Errorf("IsLoopback(%q) = %v", addr, got)
		}
	}
}
