package dashboard

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"github.com/ajeetraina/kubezilla/internal/kube"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	fakediscovery "k8s.io/client-go/discovery/fake"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
)

const leaked = "hunter2-super-secret"

// helmSecret encodes a release the way Helm's Secret driver does.
func helmSecret(t *testing.T, ns, name string, rev int, status string) *corev1.Secret {
	t.Helper()
	rel := map[string]any{
		"name": name, "namespace": ns, "version": rev,
		"info": map[string]any{"status": status, "last_deployed": "2026-12-01T10:00:00Z", "description": "Upgrade complete"},
		"chart": map[string]any{
			"metadata": map[string]any{"name": "web", "version": "1.2.3", "appVersion": "4.5.6"},
			"values":   map[string]any{"password": leaked},
		},
		"config": map[string]any{"dbPassword": leaked},
		"manifest": "---\napiVersion: v1\nkind: Secret\nmetadata:\n  name: web-creds\nstringData:\n  password: " + leaked +
			"\n---\napiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: web\n",
	}
	js, _ := json.Marshal(rel)
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	_, _ = zw.Write(js)
	_ = zw.Close()
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "sh.helm.release.v1." + name + ".v" + string(rune('0'+rev)),
			Labels: map[string]string{"owner": "helm", "name": name, "status": status}},
		Type: helmReleaseType,
		Data: map[string][]byte{"release": []byte(base64.StdEncoding.EncodeToString(gz.Bytes()))},
	}
}

func helmServer(t *testing.T) *Server {
	t.Helper()
	other := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "plain", Labels: map[string]string{"owner": "helm"}}, Type: corev1.SecretTypeOpaque}
	typed := fake.NewSimpleClientset(helmSecret(t, "shop", "web", 1, "superseded"), helmSecret(t, "shop", "web", 2, "deployed"), other)
	typed.Discovery().(*fakediscovery.FakeDiscovery).Resources = []*metav1.APIResourceList{
		{GroupVersion: "apps/v1", APIResources: []metav1.APIResource{{Name: "deployments", Kind: "Deployment", Namespaced: true}}},
		{GroupVersion: "v1", APIResources: []metav1.APIResource{{Name: "secrets", Kind: "Secret", Namespaced: true}}},
	}
	return New(&kube.Clients{Typed: typed, Dynamic: dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())}, Options{Addr: "127.0.0.1:7878"})
}

func TestHelmReleases(t *testing.T) {
	s := helmServer(t)
	rec := do(t, s, "GET", "/api/helm/releases", nil)
	if rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), leaked) {
		t.Fatal("values or manifest content leaked")
	}
	var resp struct {
		Releases []HelmRelease `json:"releases"`
		Errors   []string      `json:"errors"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if len(resp.Releases) != 1 {
		t.Fatalf("releases = %+v", resp)
	}
	r := resp.Releases[0]
	if r.Name != "web" || r.Namespace != "shop" || r.Revision != 2 || r.Revisions != 2 || r.Status != "deployed" ||
		r.Chart != "web" || r.ChartVersion != "1.2.3" || r.AppVersion != "4.5.6" || r.Updated.IsZero() {
		t.Errorf("release = %+v", r)
	}
}

func TestHelmReleaseDetail(t *testing.T) {
	s := helmServer(t)
	rec := do(t, s, "GET", "/api/helm/releases/shop/web", nil)
	if rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), leaked) {
		t.Fatal("values or manifest content leaked")
	}
	var resp struct {
		History   []HelmRelease `json:"history"`
		Resources []ObjectRef   `json:"resources"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if len(resp.History) != 2 || resp.History[0].Revision != 2 {
		t.Errorf("history = %+v", resp.History)
	}
	if len(resp.Resources) != 2 || resp.Resources[0].Kind != "Secret" || resp.Resources[0].Name != "web-creds" ||
		resp.Resources[0].Namespace != "shop" || resp.Resources[1].Resource != "deployments" {
		t.Errorf("resources = %+v", resp.Resources)
	}
	if rec := do(t, s, "GET", "/api/helm/releases/shop/nope", nil); rec.Code != 404 {
		t.Errorf("missing release: %d", rec.Code)
	}
}

func TestDecodeHelmReleaseRejectsGarbage(t *testing.T) {
	if _, err := decodeHelmRelease([]byte("not base64!")); err == nil {
		t.Error("want an error")
	}
}

func TestGitOpsStatus(t *testing.T) {
	typed := fake.NewSimpleClientset()
	typed.Discovery().(*fakediscovery.FakeDiscovery).Resources = []*metav1.APIResourceList{
		{GroupVersion: "argoproj.io/v1alpha1", APIResources: []metav1.APIResource{{Name: "applications", Kind: "Application", Namespaced: true}}},
		{GroupVersion: "kustomize.toolkit.fluxcd.io/v1", APIResources: []metav1.APIResource{{Name: "kustomizations", Kind: "Kustomization", Namespaced: true}}},
	}
	argo := schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "applications"}
	ks := schema.GroupVersionResource{Group: "kustomize.toolkit.fluxcd.io", Version: "v1", Resource: "kustomizations"}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		argo: "ApplicationList", ks: "KustomizationList",
	})
	app := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1", "kind": "Application",
		"metadata": map[string]any{"namespace": "argocd", "name": "guestbook"},
		"spec": map[string]any{"source": map[string]any{"repoURL": "https://github.com/argoproj/argocd-example-apps", "path": "guestbook", "targetRevision": "HEAD"},
			"destination": map[string]any{"server": "https://kubernetes.default.svc", "namespace": "guestbook"}},
		"status": map[string]any{
			"sync":      map[string]any{"status": "OutOfSync", "revision": "abc123"},
			"health":    map[string]any{"status": "Degraded", "message": "Deployment exceeded its progress deadline"},
			"resources": []any{map[string]any{"group": "apps", "version": "v1", "kind": "Deployment", "namespace": "guestbook", "name": "guestbook-ui", "status": "OutOfSync", "health": map[string]any{"status": "Degraded"}}},
		},
	}}
	kust := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "kustomize.toolkit.fluxcd.io/v1", "kind": "Kustomization",
		"metadata": map[string]any{"namespace": "flux-system", "name": "apps"},
		"spec":     map[string]any{"sourceRef": map[string]any{"kind": "GitRepository", "name": "flux-system"}, "path": "./apps", "suspend": true},
		"status": map[string]any{
			"conditions":          []any{map[string]any{"type": "Ready", "status": "False", "reason": "BuildFailed", "message": "kustomization path not found"}},
			"lastAppliedRevision": "main@sha1:def456",
			"inventory":           map[string]any{"entries": []any{map[string]any{"id": "shop_web_apps_Deployment", "v": "v1"}}},
		},
	}}
	ctx := context.Background()
	if _, err := dyn.Resource(argo).Namespace("argocd").Create(ctx, app, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := dyn.Resource(ks).Namespace("flux-system").Create(ctx, kust, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	s := New(&kube.Clients{Typed: typed, Dynamic: dyn}, Options{Addr: "127.0.0.1:7878"})

	rec := do(t, s, "GET", "/api/gitops", nil)
	if rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	var resp struct {
		ArgoCD gitopsAPI   `json:"argocd"`
		FluxHR gitopsAPI   `json:"fluxHelmReleases"`
		Apps   []GitOpsApp `json:"apps"`
		Errors []string    `json:"errors"`
		FluxKS gitopsAPI   `json:"fluxKustomizations"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if !resp.ArgoCD.Installed || !resp.FluxKS.Installed || resp.FluxHR.Installed {
		t.Fatalf("apis = %+v", resp)
	}
	if len(resp.Apps) != 2 {
		t.Fatalf("apps = %+v errors=%v", resp.Apps, resp.Errors)
	}
	a, k := resp.Apps[0], resp.Apps[1]
	if a.Tool != "argocd" || a.Sync != "OutOfSync" || a.Health != "Degraded" || a.Revision != "abc123" ||
		!strings.Contains(a.Source, "guestbook@HEAD") || len(a.Resources) != 1 || a.Resources[0].Health != "Degraded" {
		t.Errorf("argo app = %+v", a)
	}
	if k.Tool != "flux-kustomization" || k.Ready != "False" || k.Reason != "BuildFailed" || !k.Suspended ||
		len(k.Resources) != 1 || k.Resources[0].Name != "web" || k.Resources[0].Kind != "Deployment" || k.Resources[0].Namespace != "shop" {
		t.Errorf("flux kustomization = %+v", k)
	}
}

func TestGitOpsNotInstalled(t *testing.T) {
	rec := do(t, testServer(t, false), "GET", "/api/gitops", nil)
	var resp map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if apps, _ := resp["apps"].([]any); rec.Code != 200 || len(apps) != 0 {
		t.Errorf("%d %v", rec.Code, resp)
	}
}
