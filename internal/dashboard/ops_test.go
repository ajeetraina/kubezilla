package dashboard

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ajeetraina/kubezilla/internal/kube"
	"github.com/ajeetraina/kubezilla/internal/llm"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/intstr"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

var postHdr = map[string]string{"X-KubeZilla": "1", "Origin": "http://127.0.0.1:7878"}

func readyPod(name, app string, created time.Time) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: name, Labels: map[string]string{"app": app}, CreationTimestamp: metav1.NewTime(created)},
		Spec: corev1.PodSpec{Containers: []corev1.Container{
			{Name: "web", Ports: []corev1.ContainerPort{{Name: "http", ContainerPort: 8080}}},
			{Name: "sidecar"},
		}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}},
	}
}

func opsServer(t *testing.T, enableActions bool, objs ...runtime.Object) (*Server, *fake.Clientset) {
	t.Helper()
	now := time.Now()
	notReady := readyPod("web-0-notready", "web", now)
	notReady.Status.Conditions[0].Status = corev1.ConditionFalse
	base := []runtime.Object{
		readyPod("web-1", "web", now.Add(-time.Hour)),
		readyPod("web-2", "web", now),
		notReady,
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "web"},
			Spec: appsv1.DeploymentSpec{Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}}}},
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "web"}, Spec: corev1.ServiceSpec{
			Selector: map[string]string{"app": "web"},
			Ports:    []corev1.ServicePort{{Port: 80, TargetPort: intstr.FromString("http")}},
		}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "creds", ResourceVersion: "7"},
			Data: map[string][]byte{"user": []byte("admin"), "pass": []byte("s3cret"), "blob": {0xff, 0x00, 0x01}}},
	}
	typed := fake.NewSimpleClientset(append(base, objs...)...)
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{})
	s := New(&kube.Clients{Typed: typed, Dynamic: dyn}, Options{Addr: "127.0.0.1:7878", EnableActions: enableActions,
		NewProvider: func() (llm.Provider, error) { return &llm.Mock{Reply: "all pods are healthy"}, nil }})
	return s, typed
}

func opsDo(t *testing.T, s *Server, method, path, body string, hdr map[string]string) *httptest.ResponseRecorder {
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

// ---- port-forward ----

func TestPortForwardResolvesServiceAndAudits(t *testing.T) {
	s, _ := opsServer(t, true)
	var gotPod string
	var gotPort int
	stopped := make(chan struct{})
	done := make(chan struct{})
	s.forwards.start = func(_ *kube.Clients, ns, pod string, port int, _ func(string)) (int, func(), <-chan struct{}, error) {
		gotPod, gotPort = pod, port
		return 45678, func() { close(stopped) }, done, nil
	}

	rec := opsDo(t, s, "POST", "/api/portforward", `{"namespace":"shop","kind":"service","name":"web","port":80}`, postHdr)
	if rec.Code != 200 {
		t.Fatalf("start: %d %s", rec.Code, rec.Body)
	}
	var fw Forward
	_ = json.Unmarshal(rec.Body.Bytes(), &fw)
	if gotPod != "web-1" || gotPort != 8080 { // first ready pod by name; named targetPort resolved
		t.Errorf("forwarded to %s:%d, want web-1:8080", gotPod, gotPort)
	}
	if fw.LocalPort != 45678 || fw.URL != "http://127.0.0.1:45678/" || fw.RemotePort != 8080 {
		t.Errorf("bad forward %+v", fw)
	}

	rec = opsDo(t, s, "GET", "/api/portforward", "", nil)
	var list []Forward
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	if len(list) != 1 || list[0].ID != fw.ID {
		t.Fatalf("list: %s", rec.Body)
	}

	if rec := opsDo(t, s, "DELETE", "/api/portforward/"+fw.ID, "", postHdr); rec.Code != 200 {
		t.Fatalf("stop: %d %s", rec.Code, rec.Body)
	}
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("forward not stopped")
	}
	if len(s.forwards.list()) != 0 {
		t.Error("forward still listed after stop")
	}
	a := s.audit.list()
	if len(a) != 2 || a[0].Action != "StopPortForward" || a[1].Action != "PortForward" || !strings.Contains(a[1].Target, "127.0.0.1:45678") {
		t.Errorf("audit: %+v", a)
	}
	close(done)
}

func TestPortForwardPodDefaultPortAndReadOnly(t *testing.T) {
	ro, _ := opsServer(t, false)
	if rec := opsDo(t, ro, "POST", "/api/portforward", `{"namespace":"shop","kind":"pod","name":"web-1"}`, postHdr); rec.Code != http.StatusForbidden {
		t.Errorf("read-only: want 403, got %d", rec.Code)
	}

	s, _ := opsServer(t, true)
	stops := 0
	s.forwards.start = func(_ *kube.Clients, _, _ string, port int, _ func(string)) (int, func(), <-chan struct{}, error) {
		if port != 8080 {
			t.Errorf("default port = %d, want first container port 8080", port)
		}
		return 40000, func() { stops++ }, make(chan struct{}), nil
	}
	if rec := opsDo(t, s, "POST", "/api/portforward", `{"namespace":"shop","kind":"pod","name":"web-1"}`, postHdr); rec.Code != 200 {
		t.Fatalf("start: %d %s", rec.Code, rec.Body)
	}
	// No port on a service: its first port, reported as the service port.
	rec := opsDo(t, s, "POST", "/api/portforward", `{"namespace":"shop","kind":"service","name":"web"}`, postHdr)
	var fw Forward
	_ = json.Unmarshal(rec.Body.Bytes(), &fw)
	if rec.Code != 200 || fw.Port != 80 || fw.RemotePort != 8080 {
		t.Errorf("service default port: %d %+v", rec.Code, fw)
	}
	if rec := opsDo(t, s, "POST", "/api/portforward", `{"namespace":"shop","kind":"service","name":"web","port":9999}`, postHdr); rec.Code != http.StatusBadRequest {
		t.Errorf("unknown service port: want 400, got %d", rec.Code)
	}
	s.forwards.stopAll() // what shutdown does
	if stops != 2 || len(s.forwards.list()) != 0 {
		t.Errorf("stopAll: stops=%d, left=%d", stops, len(s.forwards.list()))
	}
}

// ---- workload logs ----

func TestWorkloadLogsMergesAllPods(t *testing.T) {
	s, _ := opsServer(t, false)
	rec := opsDo(t, s, "GET", "/api/workloads/deployments/shop/web/logs?tail=10", "", nil)
	if rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	body := rec.Body.String()
	// The fake clientset answers every log request with "fake logs".
	for _, want := range []string{"web-1/web fake logs", "web-1/sidecar fake logs", "web-2/web fake logs", "web-0-notready/web fake logs"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in:\n%s", want, body)
		}
	}

	req := httptest.NewRequest("GET", "/api/workloads/deployments/shop/web/logs?container=web", nil)
	req.Host = "127.0.0.1:7878"
	req.Header.Set("Accept", "text/event-stream")
	rec = httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	sse := rec.Body.String()
	if !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/event-stream") || !strings.Contains(sse, "event: meta") ||
		!strings.Contains(sse, `"pod":"web-2","container":"web"`) || strings.Contains(sse, "sidecar") || !strings.Contains(sse, "event: end") {
		t.Errorf("bad SSE:\n%s", sse)
	}

	if rec := opsDo(t, s, "GET", "/api/workloads/pods/shop/web/logs", "", nil); rec.Code != http.StatusBadRequest {
		t.Errorf("unsupported resource: want 400, got %d", rec.Code)
	}
}

func TestMergeLogLines(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	ts, text := splitTimestamp("2026-01-01T00:00:02.5Z hello world")
	if !ts.Equal(t0.Add(2500*time.Millisecond)) || text != "hello world" {
		t.Errorf("splitTimestamp: %v %q", ts, text)
	}
	lines := []logLine{
		{Pod: "a", Time: t0.Add(3 * time.Second), Line: "a3"},
		{Pod: "a", Time: t0.Add(1 * time.Second), Line: "a1"},
		{Pod: "b", Time: t0.Add(2 * time.Second), Line: "b2"},
		{Pod: "b", Time: t0.Add(4 * time.Second), Line: "b4"},
	}
	got := mergeLogLines(lines, 3)
	var order []string
	for _, l := range got {
		order = append(order, l.Line)
	}
	if strings.Join(order, ",") != "b2,a3,b4" {
		t.Errorf("merged %v", order)
	}
}

// ---- secrets ----

func TestSecretGetHidesValuesUntilRevealed(t *testing.T) {
	s, _ := opsServer(t, false)
	rec := opsDo(t, s, "GET", "/api/secrets/shop/creds", "", nil)
	if strings.Contains(rec.Body.String(), "s3cret") || strings.Contains(rec.Body.String(), "admin") {
		t.Fatalf("values leaked without reveal: %s", rec.Body)
	}
	var v SecretView
	_ = json.Unmarshal(rec.Body.Bytes(), &v)
	if v.ResourceVersion != "7" || len(v.Keys) != 3 || v.Keys[0].Key != "blob" || !v.Keys[0].Binary || v.Keys[1].Binary {
		t.Errorf("view: %+v", v)
	}
	rec = opsDo(t, s, "GET", "/api/secrets/shop/creds/value?key=pass", "", nil)
	if !strings.Contains(rec.Body.String(), `"value":"s3cret"`) {
		t.Errorf("reveal: %s", rec.Body)
	}
	rec = opsDo(t, s, "GET", "/api/secrets/shop/creds/value?key=blob", "", nil)
	if !strings.Contains(rec.Body.String(), base64.StdEncoding.EncodeToString([]byte{0xff, 0, 1})) {
		t.Errorf("binary reveal should be base64: %s", rec.Body)
	}
}

func TestSecretSaveKeepsRenamesAndAudits(t *testing.T) {
	s, typed := opsServer(t, true)
	body := `{"resourceVersion":"7","entries":[
		{"key":"user","value":"root"},
		{"key":"password","keep":true,"from":"pass"},
		{"key":"blob","keep":true},
		{"key":"cert","value":"AAEC","binary":true}]}`
	rec := opsDo(t, s, "POST", "/api/secrets/shop/creds", body, postHdr)
	if rec.Code != 200 {
		t.Fatalf("save: %d %s", rec.Code, rec.Body)
	}
	sec, _ := typed.CoreV1().Secrets("shop").Get(t.Context(), "creds", metav1.GetOptions{})
	if string(sec.Data["user"]) != "root" || string(sec.Data["password"]) != "s3cret" || len(sec.Data["blob"]) != 3 ||
		string(sec.Data["cert"]) != "\x00\x01\x02" || sec.Data["pass"] != nil {
		t.Errorf("saved data wrong: %q", sec.Data)
	}
	a := s.audit.list()
	if len(a) != 1 || a[0].Action != "EditSecret" || !strings.Contains(a[0].Target, "added cert,password") ||
		!strings.Contains(a[0].Target, "removed pass") || strings.Contains(a[0].Target, "root") || strings.Contains(a[0].Target, "s3cret") {
		t.Errorf("audit: %+v", a)
	}
}

func TestSecretSaveConflictAndValidation(t *testing.T) {
	s, typed := opsServer(t, true)
	typed.PrependReactor("update", "secrets", func(a k8stesting.Action) (bool, runtime.Object, error) {
		obj := a.(k8stesting.UpdateAction).GetObject().(*corev1.Secret)
		if obj.ResourceVersion != "7" {
			return true, nil, apierrors.NewConflict(schema.GroupResource{Resource: "secrets"}, obj.Name, nil)
		}
		return false, nil, nil
	})
	rec := opsDo(t, s, "POST", "/api/secrets/shop/creds", `{"resourceVersion":"6","entries":[{"key":"user","value":"x"}]}`, postHdr)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "changed by someone else") {
		t.Errorf("stale save: want 409, got %d %s", rec.Code, rec.Body)
	}
	if rec := opsDo(t, s, "POST", "/api/secrets/shop/creds", `{"resourceVersion":"7","entries":[{"key":"bad key!","value":"x"}]}`, postHdr); rec.Code != http.StatusBadRequest {
		t.Errorf("invalid key: want 400, got %d", rec.Code)
	}
	if rec := opsDo(t, s, "POST", "/api/secrets/shop/creds", `{"resourceVersion":"7","entries":[{"key":"a","value":"%%","binary":true}]}`, postHdr); rec.Code != http.StatusBadRequest {
		t.Errorf("bad base64: want 400, got %d", rec.Code)
	}
	ro, _ := opsServer(t, false)
	if rec := opsDo(t, ro, "POST", "/api/secrets/shop/creds", `{"resourceVersion":"7","entries":[]}`, postHdr); rec.Code != http.StatusForbidden {
		t.Errorf("read-only: want 403, got %d", rec.Code)
	}
}

// ---- streamed chat ----

func TestClusterChatStreams(t *testing.T) {
	s, _ := opsServer(t, false)
	rec := opsDo(t, s, "POST", "/api/chat?stream=1&namespace=shop", `{"messages":[{"role":"user","content":"status?"}]}`, postHdr)
	if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/event-stream") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	raw, _ := io.ReadAll(rec.Body)
	var deltas []string
	var done map[string]any
	for _, block := range strings.Split(string(raw), "\n\n") {
		event, data := "", ""
		for _, line := range strings.Split(block, "\n") {
			if v, ok := strings.CutPrefix(line, "event: "); ok {
				event = v
			}
			if v, ok := strings.CutPrefix(line, "data: "); ok {
				data = v
			}
		}
		switch event {
		case "":
			var d struct{ Delta string }
			if json.Unmarshal([]byte(data), &d) == nil && d.Delta != "" {
				deltas = append(deltas, d.Delta)
			}
		case "done":
			_ = json.Unmarshal([]byte(data), &done)
		}
	}
	if len(deltas) < 2 || strings.Join(deltas, "") != "all pods are healthy" {
		t.Errorf("deltas %q", deltas)
	}
	if done["reply"] != "all pods are healthy" || done["model"] != "mock" {
		t.Errorf("done %v", done)
	}

	// Without stream=1 the endpoint still answers with one JSON reply.
	rec = opsDo(t, s, "POST", "/api/chat", `{"messages":[{"role":"user","content":"status?"}]}`, postHdr)
	if !strings.Contains(rec.Body.String(), `"reply":"all pods are healthy"`) {
		t.Errorf("non-streaming: %s", rec.Body)
	}
}
