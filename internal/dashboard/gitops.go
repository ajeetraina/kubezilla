package dashboard

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/discovery"
	"sigs.k8s.io/yaml"
)

// Helm releases are read straight from Helm's storage Secrets (type
// helm.sh/release.v1), so there is no Helm SDK dependency. Only metadata
// leaves the server: values and rendered manifests can hold secrets and are
// never returned.

const helmReleaseType = "helm.sh/release.v1"

// maxReleaseBytes bounds a decompressed release record (gzip bombs).
const maxReleaseBytes = 32 << 20

func (s *Server) registerGitOpsRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/helm/releases", s.handleHelmReleases)
	mux.HandleFunc("GET /api/helm/releases/{namespace}/{name}", s.handleHelmRelease)
	mux.HandleFunc("GET /api/gitops", s.handleGitOps)
}

// HelmRelease is the metadata of one Helm release revision.
type HelmRelease struct {
	Name         string    `json:"name"`
	Namespace    string    `json:"namespace"`
	Chart        string    `json:"chart"`
	ChartVersion string    `json:"chartVersion"`
	AppVersion   string    `json:"appVersion,omitempty"`
	Status       string    `json:"status"`
	Revision     int       `json:"revision"`
	Updated      time.Time `json:"updated"`
	Description  string    `json:"description,omitempty"`
	Revisions    int       `json:"revisions,omitempty"`
}

// helmRecord is the subset of Helm's release JSON we decode. Config (values),
// Manifest and Hooks are deliberately absent except Manifest, which is only
// parsed for object references.
type helmRecord struct {
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
	Version   int    `json:"version"`
	Info      struct {
		Status        string    `json:"status"`
		Description   string    `json:"description"`
		LastDeployed  time.Time `json:"last_deployed"`
		FirstDeployed time.Time `json:"first_deployed"`
	} `json:"info"`
	Chart struct {
		Metadata struct {
			Name       string `json:"name"`
			Version    string `json:"version"`
			AppVersion string `json:"appVersion"`
		} `json:"metadata"`
	} `json:"chart"`
	Manifest string `json:"manifest"`
}

// decodeHelmRelease undoes Helm's encoding: base64 → (gzip) → JSON.
func decodeHelmRelease(data []byte) (*helmRecord, error) {
	raw := make([]byte, base64.StdEncoding.DecodedLen(len(data)))
	n, err := base64.StdEncoding.Decode(raw, data)
	if err != nil {
		return nil, fmt.Errorf("base64: %w", err)
	}
	raw = raw[:n]
	if len(raw) > 2 && raw[0] == 0x1f && raw[1] == 0x8b {
		zr, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, fmt.Errorf("gzip: %w", err)
		}
		raw, err = io.ReadAll(io.LimitReader(zr, maxReleaseBytes+1))
		if err != nil {
			return nil, fmt.Errorf("gzip: %w", err)
		}
		if len(raw) > maxReleaseBytes {
			return nil, errors.New("release record too large")
		}
	}
	var rec helmRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, fmt.Errorf("json: %w", err)
	}
	return &rec, nil
}

func (rec *helmRecord) row() HelmRelease {
	updated := rec.Info.LastDeployed
	if updated.IsZero() {
		updated = rec.Info.FirstDeployed
	}
	return HelmRelease{
		Name: rec.Name, Namespace: rec.Namespace, Status: rec.Info.Status, Revision: rec.Version,
		Chart: rec.Chart.Metadata.Name, ChartVersion: rec.Chart.Metadata.Version, AppVersion: rec.Chart.Metadata.AppVersion,
		Updated: updated, Description: rec.Info.Description,
	}
}

// helmSecrets lists Helm storage Secrets, optionally for one release.
func (s *Server) helmSecrets(ctx context.Context, ns, release string) ([]corev1.Secret, error) {
	sel := "owner=helm"
	if release != "" {
		sel += ",name=" + release
	}
	l, err := s.kc(ctx).Typed.CoreV1().Secrets(ns).List(ctx, metav1.ListOptions{LabelSelector: sel})
	if err != nil {
		return nil, err
	}
	out := l.Items[:0]
	for _, sec := range l.Items {
		if sec.Type == helmReleaseType {
			out = append(out, sec)
		}
	}
	return out, nil
}

func (s *Server) handleHelmReleases(w http.ResponseWriter, r *http.Request) {
	secs, err := s.helmSecrets(r.Context(), r.URL.Query().Get("namespace"), "")
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	latest := map[string]HelmRelease{}
	count := map[string]int{}
	var errs []string
	for i := range secs {
		rec, err := decodeHelmRelease(secs[i].Data["release"])
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s/%s: %v", secs[i].Namespace, secs[i].Name, err))
			continue
		}
		row := rec.row()
		if row.Namespace == "" {
			row.Namespace = secs[i].Namespace
		}
		key := row.Namespace + "/" + row.Name
		count[key]++
		if cur, ok := latest[key]; !ok || row.Revision > cur.Revision {
			latest[key] = row
		}
	}
	rows := make([]HelmRelease, 0, len(latest))
	for k, row := range latest {
		row.Revisions = count[k]
		rows = append(rows, row)
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Namespace != rows[j].Namespace {
			return rows[i].Namespace < rows[j].Namespace
		}
		return rows[i].Name < rows[j].Name
	})
	writeJSON(w, map[string]any{"releases": rows, "errors": errs})
}

// ObjectRef points at a Kubernetes object the UI can open.
type ObjectRef struct {
	Group      string `json:"group"`
	Version    string `json:"version"`
	Resource   string `json:"resource,omitempty"`
	Kind       string `json:"kind"`
	Namespace  string `json:"namespace,omitempty"`
	Name       string `json:"name"`
	Namespaced bool   `json:"namespaced"`
	Status     string `json:"status,omitempty"`
	Health     string `json:"health,omitempty"`
}

// resolve fills in the resource and scope from the REST mapper (best effort).
func (s *Server) resolve(ref ObjectRef) ObjectRef {
	gvk := schema.GroupVersionKind{Group: ref.Group, Version: ref.Version, Kind: ref.Kind}
	var err error
	if ref.Version == "" {
		m, merr := s.restMapper().RESTMapping(gvk.GroupKind())
		if merr == nil {
			ref.Version, ref.Resource, ref.Namespaced = m.Resource.Version, m.Resource.Resource, m.Scope.Name() == "namespace"
		}
		err = merr
	} else if m, merr := s.restMapper().RESTMapping(gvk.GroupKind(), gvk.Version); merr == nil {
		ref.Resource, ref.Namespaced = m.Resource.Resource, m.Scope.Name() == "namespace"
	} else {
		err = merr
	}
	if err != nil {
		ref.Namespaced = ref.Namespace != ""
	}
	if !ref.Namespaced {
		ref.Namespace = ""
	}
	return ref
}

// manifestRefs lists the objects in a rendered manifest — kind and name only.
func manifestRefs(manifest, defaultNS string) []ObjectRef {
	var refs []ObjectRef
	dec := utilyaml.NewYAMLReader(bufio.NewReader(strings.NewReader(manifest)))
	for {
		doc, err := dec.Read()
		if err != nil {
			break
		}
		var m struct {
			APIVersion string `json:"apiVersion"`
			Kind       string `json:"kind"`
			Metadata   struct {
				Name      string `json:"name"`
				Namespace string `json:"namespace"`
			} `json:"metadata"`
		}
		if yaml.Unmarshal(doc, &m) != nil || m.Kind == "" || m.Metadata.Name == "" {
			continue
		}
		gv, _ := schema.ParseGroupVersion(m.APIVersion)
		ns := m.Metadata.Namespace
		if ns == "" {
			ns = defaultNS
		}
		refs = append(refs, ObjectRef{Group: gv.Group, Version: gv.Version, Kind: m.Kind, Namespace: ns, Name: m.Metadata.Name})
	}
	return refs
}

func (s *Server) handleHelmRelease(w http.ResponseWriter, r *http.Request) {
	ns, name := r.PathValue("namespace"), r.PathValue("name")
	secs, err := s.helmSecrets(r.Context(), ns, name)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	var history []HelmRelease
	var latest *helmRecord
	for i := range secs {
		rec, err := decodeHelmRelease(secs[i].Data["release"])
		if err != nil || rec.Name != name {
			continue
		}
		history = append(history, rec.row())
		if latest == nil || rec.Version > latest.Version {
			latest = rec
		}
	}
	if latest == nil {
		writeErr(w, http.StatusNotFound, fmt.Errorf("no Helm release %s/%s", ns, name))
		return
	}
	sort.Slice(history, func(i, j int) bool { return history[i].Revision > history[j].Revision })
	refs := manifestRefs(latest.Manifest, ns)
	for i := range refs {
		refs[i] = s.resolve(refs[i])
	}
	writeJSON(w, map[string]any{"release": latest.row(), "history": history, "resources": nonNilRefs(refs)})
}

func nonNilRefs(r []ObjectRef) []ObjectRef {
	if r == nil {
		return []ObjectRef{}
	}
	return r
}

// ---- Argo CD and Flux ----

type gitopsAPI struct {
	Installed bool   `json:"installed"`
	Version   string `json:"version,omitempty"`
}

// GitOpsApp is one Argo CD Application, Flux Kustomization or Flux
// HelmRelease, reduced to what an operator scans for: in sync? healthy?
type GitOpsApp struct {
	Tool      string      `json:"tool"` // argocd | flux-kustomization | flux-helmrelease
	Kind      string      `json:"kind"`
	Group     string      `json:"group"`
	Version   string      `json:"version"`
	Resource  string      `json:"resource"`
	Namespace string      `json:"namespace"`
	Name      string      `json:"name"`
	Source    string      `json:"source,omitempty"`
	Revision  string      `json:"revision,omitempty"`
	Target    string      `json:"target,omitempty"`
	Sync      string      `json:"sync,omitempty"`   // Argo: Synced | OutOfSync | Unknown
	Health    string      `json:"health,omitempty"` // Argo: Healthy | Progressing | Degraded | …
	Ready     string      `json:"ready,omitempty"`  // Flux: True | False | Unknown
	Reason    string      `json:"reason,omitempty"`
	Message   string      `json:"message,omitempty"`
	Suspended bool        `json:"suspended,omitempty"`
	Resources []ObjectRef `json:"resources"`
	// HelmRelease is "<namespace>/<name>" of the Helm release a Flux
	// HelmRelease manages, so the UI can open it.
	HelmRelease string `json:"helmRelease,omitempty"`
}

var (
	argoGroup   = "argoproj.io"
	fluxKSGroup = "kustomize.toolkit.fluxcd.io"
	fluxHRGroup = "helm.toolkit.fluxcd.io"
)

// gitopsAPIs finds which GitOps controllers' APIs the cluster serves.
func gitopsAPIs(d discovery.DiscoveryInterface) map[string]gitopsAPI {
	out := map[string]gitopsAPI{}
	groups, err := d.ServerGroups()
	if err != nil || groups == nil {
		return out
	}
	for _, g := range groups.Groups {
		switch g.Name {
		case argoGroup, fluxKSGroup, fluxHRGroup:
			out[g.Name] = gitopsAPI{Installed: true, Version: g.PreferredVersion.Version}
		}
	}
	return out
}

func (s *Server) handleGitOps(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	ns := r.URL.Query().Get("namespace")
	kc := s.kc(ctx)
	apis := gitopsAPIs(kc.Typed.Discovery())
	resp := map[string]any{
		"argocd":             apis[argoGroup],
		"fluxKustomizations": apis[fluxKSGroup],
		"fluxHelmReleases":   apis[fluxHRGroup],
	}
	apps := []GitOpsApp{}
	var errs []string
	list := func(group, resource, kind string, conv func(*unstructured.Unstructured) GitOpsApp) {
		a, ok := apis[group]
		if !ok {
			return
		}
		gvr := schema.GroupVersionResource{Group: group, Version: a.Version, Resource: resource}
		l, err := kc.Dynamic.Resource(gvr).Namespace(ns).List(ctx, metav1.ListOptions{Limit: 2000})
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", kind, err))
			return
		}
		for i := range l.Items {
			app := conv(&l.Items[i])
			app.Kind, app.Group, app.Version, app.Resource = kind, group, a.Version, resource
			app.Namespace, app.Name = l.Items[i].GetNamespace(), l.Items[i].GetName()
			for j := range app.Resources {
				app.Resources[j] = s.resolve(app.Resources[j])
			}
			apps = append(apps, app)
		}
	}
	list(argoGroup, "applications", "Application", argoApp)
	list(fluxKSGroup, "kustomizations", "Kustomization", fluxKustomization)
	list(fluxHRGroup, "helmreleases", "HelmRelease", fluxHelmRelease)
	sort.SliceStable(apps, func(i, j int) bool {
		if apps[i].Tool != apps[j].Tool {
			return apps[i].Tool < apps[j].Tool
		}
		if apps[i].Namespace != apps[j].Namespace {
			return apps[i].Namespace < apps[j].Namespace
		}
		return apps[i].Name < apps[j].Name
	})
	resp["apps"], resp["errors"] = apps, errs
	writeJSON(w, resp)
}

func str(o map[string]any, path ...string) string {
	v, _, _ := unstructured.NestedFieldNoCopy(o, path...)
	switch t := v.(type) {
	case string:
		return t
	case int64:
		return strconv.FormatInt(t, 10)
	case bool:
		return strconv.FormatBool(t)
	}
	return ""
}

func argoApp(u *unstructured.Unstructured) GitOpsApp {
	o := u.Object
	app := GitOpsApp{Tool: "argocd", Resources: []ObjectRef{}}
	src := map[string]any{}
	if m, ok, _ := unstructured.NestedMap(o, "spec", "source"); ok {
		src = m
	} else if l, ok, _ := unstructured.NestedSlice(o, "spec", "sources"); ok && len(l) > 0 {
		if m, ok := l[0].(map[string]any); ok {
			src = m
		}
	}
	app.Source = str(src, "repoURL")
	if p := str(src, "path"); p != "" {
		app.Source += " " + p
	} else if c := str(src, "chart"); c != "" {
		app.Source += " " + c
	}
	if t := str(src, "targetRevision"); t != "" {
		app.Source += "@" + t
	}
	app.Target = strings.TrimSpace(orDefault(str(o, "spec", "destination", "name"), str(o, "spec", "destination", "server")) + " " + str(o, "spec", "destination", "namespace"))
	app.Sync = str(o, "status", "sync", "status")
	app.Revision = str(o, "status", "sync", "revision")
	app.Health = str(o, "status", "health", "status")
	app.Reason = str(o, "status", "operationState", "phase")
	app.Message = str(o, "status", "health", "message")
	if conds, ok, _ := unstructured.NestedSlice(o, "status", "conditions"); ok && len(conds) > 0 {
		if c, ok := conds[0].(map[string]any); ok && app.Message == "" {
			app.Message = str(c, "message")
		}
	}
	if app.Message == "" {
		app.Message = str(o, "status", "operationState", "message")
	}
	if res, ok, _ := unstructured.NestedSlice(o, "status", "resources"); ok {
		for _, x := range res {
			m, ok := x.(map[string]any)
			if !ok {
				continue
			}
			app.Resources = append(app.Resources, ObjectRef{Group: str(m, "group"), Version: str(m, "version"), Kind: str(m, "kind"),
				Namespace: str(m, "namespace"), Name: str(m, "name"), Status: str(m, "status"), Health: str(m, "health", "status")})
		}
	}
	return app
}

// fluxReady returns the Flux Ready condition's status, reason and message.
func fluxReady(o map[string]any) (string, string, string) {
	conds, _, _ := unstructured.NestedSlice(o, "status", "conditions")
	for _, x := range conds {
		if c, ok := x.(map[string]any); ok && str(c, "type") == "Ready" {
			return str(c, "status"), str(c, "reason"), str(c, "message")
		}
	}
	return "Unknown", "", ""
}

func fluxKustomization(u *unstructured.Unstructured) GitOpsApp {
	o := u.Object
	app := GitOpsApp{Tool: "flux-kustomization", Resources: []ObjectRef{}}
	app.Ready, app.Reason, app.Message = fluxReady(o)
	app.Source = strings.TrimSpace(str(o, "spec", "sourceRef", "kind") + "/" + str(o, "spec", "sourceRef", "name") + " " + str(o, "spec", "path"))
	app.Revision = str(o, "status", "lastAppliedRevision")
	app.Target = str(o, "spec", "targetNamespace")
	app.Suspended, _, _ = unstructured.NestedBool(o, "spec", "suspend")
	entries, _, _ := unstructured.NestedSlice(o, "status", "inventory", "entries")
	for _, x := range entries {
		m, ok := x.(map[string]any)
		if !ok {
			continue
		}
		// Inventory IDs are "<namespace>_<name>_<group>_<kind>".
		parts := strings.Split(str(m, "id"), "_")
		if len(parts) != 4 {
			continue
		}
		app.Resources = append(app.Resources, ObjectRef{Namespace: parts[0], Name: parts[1], Group: parts[2], Kind: parts[3], Version: str(m, "v")})
	}
	return app
}

func fluxHelmRelease(u *unstructured.Unstructured) GitOpsApp {
	o := u.Object
	app := GitOpsApp{Tool: "flux-helmrelease", Resources: []ObjectRef{}}
	app.Ready, app.Reason, app.Message = fluxReady(o)
	chart := str(o, "spec", "chart", "spec", "chart")
	if v := str(o, "spec", "chart", "spec", "version"); v != "" {
		chart += "@" + v
	}
	if chart == "" {
		chart = strings.TrimSpace(str(o, "spec", "chartRef", "kind") + "/" + str(o, "spec", "chartRef", "name"))
	}
	app.Source = chart
	app.Revision = str(o, "status", "lastAttemptedRevision")
	if hist, ok, _ := unstructured.NestedSlice(o, "status", "history"); ok && len(hist) > 0 {
		if h, ok := hist[0].(map[string]any); ok && app.Revision == "" {
			app.Revision = str(h, "chartVersion")
		}
	}
	app.Target = str(o, "spec", "targetNamespace")
	app.Suspended, _, _ = unstructured.NestedBool(o, "spec", "suspend")
	relNS := orDefault(str(o, "spec", "storageNamespace"), orDefault(app.Target, u.GetNamespace()))
	relName := str(o, "spec", "releaseName")
	if relName == "" {
		relName = u.GetName()
		if app.Target != "" {
			relName = app.Target + "-" + relName
		}
	}
	if hist, ok, _ := unstructured.NestedSlice(o, "status", "history"); ok && len(hist) > 0 {
		if h, ok := hist[0].(map[string]any); ok && str(h, "name") != "" {
			relName, relNS = str(h, "name"), orDefault(str(h, "namespace"), relNS)
		}
	}
	app.HelmRelease = relNS + "/" + relName
	return app
}
