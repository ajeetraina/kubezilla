package aibom

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"github.com/ajeetraina/kubezilla/internal/kube"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	fakediscovery "k8s.io/client-go/discovery/fake"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
)

const secretValue = "sk-THIS-MUST-NEVER-APPEAR"

var ctrl = true

func owned(kind, name, uid string) []metav1.OwnerReference {
	return []metav1.OwnerReference{{Kind: kind, Name: name, UID: types.UID("u-" + uidOr(uid, name)), Controller: &ctrl}}
}

func uidOr(uid, name string) string {
	if uid != "" {
		return uid
	}
	return name
}

func gpu(res string, n int64) corev1.ResourceRequirements {
	q := *resource.NewQuantity(n, resource.DecimalSI)
	return corev1.ResourceRequirements{Limits: corev1.ResourceList{corev1.ResourceName(res): q}}
}

const digest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func fixtures() []runtime.Object {
	vllmPod := func(name string) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "ml", Name: name, OwnerReferences: owned("ReplicaSet", "vllm-7d9", "")},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{
				Name: "server", Image: "vllm/vllm-openai:v0.6.3",
				Args:      []string{"--model", "meta-llama/Llama-3.1-8B-Instruct", "--port", "8000"},
				Env:       []corev1.EnvVar{{Name: "HF_TOKEN", ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "hf"}, Key: "token"}}}},
				Resources: gpu("nvidia.com/gpu", 1),
			}}},
			Status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{{Name: "server", ImageID: "docker.io/vllm/vllm-openai@" + digest}}},
		}
	}
	rs := &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Namespace: "ml", Name: "vllm-7d9", OwnerReferences: owned("Deployment", "vllm", "")}}
	return []runtime.Object{
		rs, vllmPod("vllm-7d9-a"), vllmPod("vllm-7d9-b"),
		&corev1.Pod{ // detected by label only
			ObjectMeta: metav1.ObjectMeta{Namespace: "ml", Name: "local-llm", Labels: map[string]string{"app": "ollama"}},
			Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "main", Image: "busybox:1.36", Command: []string{"sleep", "3600"}}}},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "tools", Name: "llama", OwnerReferences: owned("StatefulSet", "llama", "")},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{
				Name: "llama", Image: "ghcr.io/ggml-org/llama.cpp:server",
				Command: []string{"/app/llama-server"}, Args: []string{"-m", "/models/qwen.gguf"},
			}}},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "tools", Name: "github-mcp", Labels: map[string]string{"app": "github-mcp-server"}},
			Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "srv", Image: "ghcr.io/github/github-mcp-server:latest"}}},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "chatbot"},
			Spec: corev1.PodSpec{
				RuntimeClassName: ptr("gvisor"),
				Containers: []corev1.Container{{
					Name: "app", Image: "example/chatbot:1.2",
					Env: []corev1.EnvVar{
						{Name: "OPENAI_API_KEY", Value: secretValue},
						{Name: "ANTHROPIC_BASE_URL", Value: "https://api.anthropic.com/v1"},
						{Name: "DATABASE_HOST", Value: "postgres.shop.svc"},
					},
					EnvFrom: []corev1.EnvFromSource{{SecretRef: &corev1.SecretEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: "gemini-credentials"}}}},
				}},
			},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "train", Name: "finetune", OwnerReferences: owned("Job", "finetune", "")},
			Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "t", Image: "rocm/pytorch:latest", Resources: gpu("amd.com/gpu", 2)}}},
		},
		&corev1.Pod{ // not AI
			ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "web"},
			Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "nginx", Image: "nginx:1.27", Env: []corev1.EnvVar{{Name: "API_KEY", Value: "x"}}}}},
		},
		&corev1.Pod{ // finished pods are history, not inventory
			ObjectMeta: metav1.ObjectMeta{Namespace: "ml", Name: "old-ollama"},
			Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "o", Image: "ollama/ollama"}}},
			Status:     corev1.PodStatus{Phase: corev1.PodSucceeded},
		},
		&corev1.Pod{ // the Agent Sandbox's pod
			ObjectMeta: metav1.ObjectMeta{Namespace: "agents", Name: "coder", OwnerReferences: owned("Sandbox", "coder", "sb")},
			Spec: corev1.PodSpec{
				RuntimeClassName: ptr("kata-qemu"),
				Containers: []corev1.Container{{Name: "agent", Image: "example/agent@" + digest,
					Env: []corev1.EnvVar{{Name: "ANTHROPIC_API_KEY", Value: secretValue}}}},
			},
		},
		&corev1.Pod{ // KServe predictor pod
			ObjectMeta: metav1.ObjectMeta{Namespace: "ml", Name: "iris-predictor-abc", Labels: map[string]string{"serving.kserve.io/inferenceservice": "iris"}},
			Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "kserve-container", Image: "kserve/sklearnserver:v0.14.0"}}},
		},
	}
}

func ptr[T any](v T) *T { return &v }

func testClients(t *testing.T) *kube.Clients {
	t.Helper()
	typed := fake.NewSimpleClientset(fixtures()...)
	typed.Discovery().(*fakediscovery.FakeDiscovery).Resources = []*metav1.APIResourceList{
		{GroupVersion: "agents.x-k8s.io/v1alpha1", APIResources: []metav1.APIResource{{Name: "sandboxes", Kind: "Sandbox", Namespaced: true}}},
		{GroupVersion: "serving.kserve.io/v1beta1", APIResources: []metav1.APIResource{{Name: "inferenceservices", Kind: "InferenceService", Namespaced: true}}},
	}
	sbGVR := schema.GroupVersionResource{Group: "agents.x-k8s.io", Version: "v1alpha1", Resource: "sandboxes"}
	isGVR := schema.GroupVersionResource{Group: "serving.kserve.io", Version: "v1beta1", Resource: "inferenceservices"}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		sbGVR: "SandboxList", isGVR: "InferenceServiceList",
	})
	create := func(gvr schema.GroupVersionResource, obj map[string]interface{}) {
		u := &unstructured.Unstructured{Object: obj}
		if _, err := dyn.Resource(gvr).Namespace(u.GetNamespace()).Create(context.Background(), u, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	create(sbGVR, map[string]interface{}{
		"apiVersion": "agents.x-k8s.io/v1alpha1", "kind": "Sandbox",
		"metadata": map[string]interface{}{"namespace": "agents", "name": "coder", "uid": "u-sb"},
	})
	create(isGVR, map[string]interface{}{
		"apiVersion": "serving.kserve.io/v1beta1", "kind": "InferenceService",
		"metadata": map[string]interface{}{"namespace": "ml", "name": "iris", "uid": "u-iris"},
		"spec": map[string]interface{}{"predictor": map[string]interface{}{"model": map[string]interface{}{
			"modelFormat": map[string]interface{}{"name": "sklearn"},
			"storageUri":  "gs://user:pass@kfserving-examples/models/sklearn/1.0/model?token=abc",
		}}},
	})
	return &kube.Clients{Typed: typed, Dynamic: dyn}
}

func byName(inv Inventory) map[string]Item {
	m := map[string]Item{}
	for _, it := range inv.Items {
		m[it.Namespace+"/"+it.Name] = it
	}
	return m
}

func TestScan(t *testing.T) {
	inv, err := Scan(context.Background(), testClients(t), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(inv.Errors) > 0 {
		t.Fatalf("unexpected errors: %v", inv.Errors)
	}
	items := byName(inv)
	if len(inv.Items) != 8 {
		t.Fatalf("want 8 items, got %d: %+v", len(inv.Items), inv.Items)
	}

	v := items["ml/vllm"]
	if v.Category != CategoryModelServer || v.Framework != "vLLM" || v.Kind != "Deployment" || v.Owner != "Deployment/vllm" ||
		v.Replicas != 2 || v.GPUs != 2 || v.Model != "meta-llama/Llama-3.1-8B-Instruct" || v.Isolation != "runc" {
		t.Errorf("vllm item wrong: %+v", v)
	}
	if len(v.Images) != 1 || v.Images[0].Digest != digest {
		t.Errorf("vllm digest not taken from imageID: %+v", v.Images)
	}
	if len(v.Providers) != 1 || v.Providers[0] != "Hugging Face" {
		t.Errorf("HF_TOKEN not detected: %+v", v.Providers)
	}

	if o := items["ml/local-llm"]; o.Category != CategoryModelServer || o.Framework != "Ollama" || o.Kind != "Pod" {
		t.Errorf("ollama-by-label wrong: %+v", o)
	}
	if l := items["tools/llama"]; l.Framework != "llama.cpp server" || l.Model != "/models/qwen.gguf" || l.Owner != "StatefulSet/llama" {
		t.Errorf("llama.cpp wrong: %+v", l)
	}
	if m := items["tools/github-mcp"]; m.Category != CategoryMCPServer {
		t.Errorf("mcp wrong: %+v", m)
	}

	c := items["shop/chatbot"]
	if c.Category != CategoryLLMClient || c.Isolation != "gvisor" || strings.Join(c.Providers, ",") != "OpenAI,Anthropic,Google Gemini" {
		t.Errorf("chatbot wrong: %+v", c)
	}
	if g := items["train/finetune"]; g.Category != CategoryGPU || g.GPUs != 2 || g.Owner != "Job/finetune" {
		t.Errorf("gpu workload wrong: %+v", g)
	}

	a := items["agents/coder"]
	if a.Category != CategoryAgent || a.Kind != "Sandbox" || a.Isolation != "kata-qemu" || a.Replicas != 1 ||
		len(a.Providers) != 1 || a.Providers[0] != "Anthropic" || a.Images[0].Digest != digest {
		t.Errorf("sandbox wrong: %+v", a)
	}

	k := items["ml/iris"]
	if k.Category != CategoryModelServer || k.Kind != "InferenceService" || k.Framework != "KServe (sklearn)" ||
		k.Model != "gs://kfserving-examples/models/sklearn/1.0/model" || len(k.Images) != 1 {
		t.Errorf("kserve wrong: %+v", k)
	}
	if _, dup := items["ml/iris-predictor-abc"]; dup {
		t.Error("KServe predictor pod listed separately from its InferenceService")
	}

	if inv.Items[0].Category != CategoryAgent {
		t.Errorf("items not sorted by category: first is %s", inv.Items[0].Category)
	}
	if inv.Summary[CategoryModelServer] != 4 || inv.Summary[CategoryAgent] != 1 || inv.GPUs != 4 || inv.LLMClients != 3 {
		t.Errorf("summary wrong: %+v gpus=%d llm=%d", inv.Summary, inv.GPUs, inv.LLMClients)
	}

	raw, _ := json.Marshal(inv)
	for _, leak := range []string{secretValue, "pass@", "token=abc", "postgres.shop.svc"} {
		if strings.Contains(string(raw), leak) {
			t.Errorf("inventory leaks %q", leak)
		}
	}
}

func TestScanNamespace(t *testing.T) {
	inv, err := Scan(context.Background(), testClients(t), "tools")
	if err != nil {
		t.Fatal(err)
	}
	if len(inv.Items) != 2 {
		t.Fatalf("want 2 items in tools, got %+v", inv.Items)
	}
}

func TestDetectHelpers(t *testing.T) {
	for _, tc := range []struct {
		s, tok string
		want   bool
	}{
		{"my-tgi-server", "tgi", true},
		{"tgif", "tgi", false},
		{"python3 -m vllm.entrypoints.openai.api_server", "vllm", true},
	} {
		if got := bounded(tc.s, tc.tok); got != tc.want {
			t.Errorf("bounded(%q,%q)=%v", tc.s, tc.tok, got)
		}
	}
	for s, want := range map[string]bool{"mcp/github": true, "awslabs.aws-api-mcp-server": true, "mcpo": true, "@modelcontextprotocol/server-fs": true, "smcp": false, "nginx": false} {
		if got := isMCP(s); got != want {
			t.Errorf("isMCP(%q)=%v", s, got)
		}
	}
	for u, want := range map[string]string{
		"https://my.openai.azure.com/":                        "Azure OpenAI",
		"https://us-central1-aiplatform.googleapis.com":       "Google Vertex AI",
		"https://bedrock-runtime.us-east-1.amazonaws.com":     "AWS Bedrock",
		"https://s3.amazonaws.com":                            "",
		"http://ollama.ml.svc:11434":                          "",
		"api.openai.com/v1":                                   "OpenAI",
		"https://generativelanguage.googleapis.com/v1beta/xx": "Google Gemini",
	} {
		if _, got := providerForURL(u); got != want {
			t.Errorf("providerForURL(%q)=%q want %q", u, got, want)
		}
	}
	if p := providerForKey("AZURE_OPENAI_ENDPOINT"); p != "Azure OpenAI" {
		t.Errorf("AZURE_OPENAI_* prefix: %q", p)
	}
	if m := modelFromArgs([]string{"vllm", "serve", "Qwen/Qwen2.5-7B", "--port", "8000"}); m != "Qwen/Qwen2.5-7B" {
		t.Errorf("vllm serve model: %q", m)
	}
	// A client pointing at an in-cluster Ollama is not itself a model server.
	d := detectPod(&corev1.Pod{Spec: corev1.PodSpec{Containers: []corev1.Container{{
		Name: "ui", Image: "ghcr.io/open-webui/open-webui:main", Args: []string{"--ollama-url", "http://ollama:11434"},
	}}}})
	if _, ok := d.category(); ok {
		t.Errorf("open-webui misdetected: %+v", d)
	}
}

var (
	hexRe    = regexp.MustCompile(`^[a-f0-9]{64}$`)
	serialRe = regexp.MustCompile(`^urn:uuid:[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	cdxTypes = map[string]bool{"application": true, "framework": true, "library": true, "container": true, "platform": true,
		"operating-system": true, "device": true, "device-driver": true, "firmware": true, "file": true,
		"machine-learning-model": true, "data": true, "cryptographic-asset": true}
)

// TestCycloneDX checks the export against the CycloneDX 1.6 JSON schema's
// required fields, enums, patterns and bom-ref integrity.
func TestCycloneDX(t *testing.T) {
	inv, err := Scan(context.Background(), testClients(t), "")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(inv.CycloneDX())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), secretValue) {
		t.Fatal("CycloneDX export leaks a secret value")
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if doc["bomFormat"] != "CycloneDX" || doc["specVersion"] != "1.6" || doc["version"] != float64(1) {
		t.Fatalf("header wrong: %v %v %v", doc["bomFormat"], doc["specVersion"], doc["version"])
	}
	if !serialRe.MatchString(doc["serialNumber"].(string)) {
		t.Errorf("bad serialNumber %v", doc["serialNumber"])
	}
	md := doc["metadata"].(map[string]any)
	if _, ok := md["timestamp"].(string); !ok {
		t.Error("metadata.timestamp missing")
	}

	refs := map[string]bool{}
	addRef := func(r any) {
		s, _ := r.(string)
		if s == "" {
			return
		}
		if refs[s] {
			t.Errorf("duplicate bom-ref %q", s)
		}
		refs[s] = true
	}
	addRef(md["component"].(map[string]any)["bom-ref"])
	counts := map[string]int{}
	var walk func(cs []any, depth int)
	walk = func(cs []any, depth int) {
		for _, x := range cs {
			c := x.(map[string]any)
			typ, _ := c["type"].(string)
			if !cdxTypes[typ] {
				t.Errorf("component %v has invalid type %q", c["name"], typ)
			}
			if n, _ := c["name"].(string); n == "" {
				t.Errorf("component without name: %v", c)
			}
			if depth == 0 {
				counts[typ]++
			}
			addRef(c["bom-ref"])
			for _, h := range asSlice(c["hashes"]) {
				hm := h.(map[string]any)
				if hm["alg"] != "SHA-256" || !hexRe.MatchString(hm["content"].(string)) {
					t.Errorf("bad hash %v", hm)
				}
			}
			for _, p := range asSlice(c["properties"]) {
				pm := p.(map[string]any)
				if pm["name"] == "" {
					t.Errorf("property without name in %v", c["name"])
				}
			}
			walk(asSlice(c["components"]), depth+1)
		}
	}
	walk(asSlice(doc["components"]), 0)
	if counts["machine-learning-model"] != 4 || counts["application"] != 4 {
		t.Errorf("component types: %v", counts)
	}
	services := asSlice(doc["services"])
	if len(services) != 4 { // Anthropic, Google Gemini, Hugging Face, OpenAI
		t.Errorf("want 4 services, got %d", len(services))
	}
	for _, s := range services {
		sm := s.(map[string]any)
		if sm["name"] == "" {
			t.Error("service without name")
		}
		addRef(sm["bom-ref"])
	}
	for _, d := range asSlice(doc["dependencies"]) {
		dm := d.(map[string]any)
		if !refs[dm["ref"].(string)] {
			t.Errorf("dependency ref %v not defined", dm["ref"])
		}
		for _, on := range asSlice(dm["dependsOn"]) {
			if !refs[on.(string)] {
				t.Errorf("dependsOn %v not defined", on)
			}
		}
	}
}

func asSlice(v any) []any {
	s, _ := v.([]any)
	return s
}
