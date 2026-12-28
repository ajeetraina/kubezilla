package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/discovery/cached/memory"
	"k8s.io/client-go/restmapper"
	"sigs.k8s.io/yaml"
)

const fieldManager = "kubezilla-dashboard"

// mapper resolves kinds to resources; it is rebuilt lazily when a kind is
// unknown (e.g. a CRD installed after the dashboard started).
func (s *Server) restMapper() *restmapper.DeferredDiscoveryRESTMapper {
	s.mapperOnce.Do(func() {
		s.mapper = restmapper.NewDeferredDiscoveryRESTMapper(memory.NewMemCacheClient(s.clients.Typed.Discovery()))
	})
	return s.mapper
}

func (s *Server) mapping(gvk schema.GroupVersionKind) (*meta.RESTMapping, error) {
	m, err := s.restMapper().RESTMapping(gvk.GroupKind(), gvk.Version)
	if err != nil {
		s.restMapper().Reset()
		m, err = s.restMapper().RESTMapping(gvk.GroupKind(), gvk.Version)
	}
	return m, err
}

// ---- apply YAML ----

type applyResult struct {
	Kind      string `json:"kind"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name"`
	Result    string `json:"result"` // created | configured | unchanged | error
	Error     string `json:"error,omitempty"`
}

// handleApply server-side-applies one or more YAML/JSON documents, like
// `kubectl apply --server-side`. dryRun asks the API server to validate and
// admit without persisting, so the UI can preview before applying.
func (s *Server) handleApply(w http.ResponseWriter, r *http.Request) {
	var in struct {
		YAML      string `json:"yaml"`
		Namespace string `json:"namespace"`
		DryRun    bool   `json:"dryRun"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 2<<20)).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if !in.DryRun && !s.opts.EnableActions {
		writeErr(w, http.StatusForbidden, errActionsDisabled)
		return
	}
	objs, err := decodeDocs(in.YAML)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if len(objs) == 0 {
		writeErr(w, http.StatusBadRequest, errors.New("no Kubernetes objects found in the YAML"))
		return
	}

	results := make([]applyResult, 0, len(objs))
	for _, obj := range objs {
		res := applyResult{Kind: obj.GetKind(), Name: obj.GetName()}
		err := s.applyOne(r, obj, in.Namespace, in.DryRun, &res)
		if err != nil {
			res.Result, res.Error = "error", err.Error()
		}
		if !in.DryRun {
			s.audit.record("Apply", fmt.Sprintf("%s %s", res.Kind, joinNS(res.Namespace, res.Name)), err)
		}
		results = append(results, res)
	}
	writeJSON(w, map[string]any{"dryRun": in.DryRun, "results": results})
}

func (s *Server) applyOne(r *http.Request, obj *unstructured.Unstructured, defaultNS string, dryRun bool, res *applyResult) error {
	if obj.GetName() == "" {
		return errors.New("metadata.name is required (generateName is not supported by apply)")
	}
	m, err := s.mapping(obj.GroupVersionKind())
	if err != nil {
		return fmt.Errorf("unknown kind %s: %w", obj.GroupVersionKind(), err)
	}
	ri := s.clients.Dynamic.Resource(m.Resource)
	var client interface {
		Get(ctx contextT, name string, opts metav1.GetOptions, sub ...string) (*unstructured.Unstructured, error)
		Patch(ctx contextT, name string, pt types.PatchType, data []byte, opts metav1.PatchOptions, sub ...string) (*unstructured.Unstructured, error)
	} = ri
	if m.Scope.Name() == meta.RESTScopeNameNamespace {
		ns := obj.GetNamespace()
		if ns == "" {
			ns = firstNonEmptyStr(defaultNS, "default")
			obj.SetNamespace(ns)
		}
		res.Namespace = ns
		client = ri.Namespace(ns)
	} else {
		obj.SetNamespace("")
	}

	existing, getErr := client.Get(r.Context(), obj.GetName(), metav1.GetOptions{})
	data, err := json.Marshal(obj.Object)
	if err != nil {
		return err
	}
	opts := metav1.PatchOptions{FieldManager: fieldManager, Force: &forceApply}
	if dryRun {
		opts.DryRun = []string{metav1.DryRunAll}
	}
	out, err := client.Patch(r.Context(), obj.GetName(), types.ApplyPatchType, data, opts)
	if err != nil {
		return err
	}
	switch {
	case apierrors.IsNotFound(getErr):
		res.Result = "created"
	case getErr == nil && existing.GetResourceVersion() == out.GetResourceVersion():
		res.Result = "unchanged"
	default:
		res.Result = "configured"
	}
	return nil
}

func decodeDocs(src string) ([]*unstructured.Unstructured, error) {
	dec := utilyaml.NewYAMLOrJSONDecoder(strings.NewReader(src), 4096)
	var out []*unstructured.Unstructured
	for {
		var raw map[string]any
		if err := dec.Decode(&raw); err != nil {
			if errors.Is(err, io.EOF) {
				return out, nil
			}
			return nil, fmt.Errorf("parse YAML: %w", err)
		}
		if len(raw) == 0 {
			continue
		}
		u := &unstructured.Unstructured{Object: raw}
		if u.IsList() {
			l, err := u.ToList()
			if err != nil {
				return nil, err
			}
			for i := range l.Items {
				out = append(out, &l.Items[i])
			}
			continue
		}
		if u.GetKind() == "" || u.GetAPIVersion() == "" {
			return nil, errors.New("every document needs apiVersion and kind")
		}
		out = append(out, u)
	}
}

// ---- generic resource browser ----

// ResourceKind is one listable API resource.
type ResourceKind struct {
	Group      string `json:"group"`
	Version    string `json:"version"`
	Resource   string `json:"resource"`
	Kind       string `json:"kind"`
	Namespaced bool   `json:"namespaced"`
	Category   string `json:"category"`
}

var kindCategory = map[string]string{
	"Pod": "Workloads", "Deployment": "Workloads", "StatefulSet": "Workloads", "DaemonSet": "Workloads",
	"ReplicaSet": "Workloads", "Job": "Workloads", "CronJob": "Workloads",
	"Service": "Network", "Ingress": "Network", "IngressClass": "Network", "NetworkPolicy": "Network", "EndpointSlice": "Network",
	"Gateway": "Network", "HTTPRoute": "Network",
	"ConfigMap": "Config", "Secret": "Config", "HorizontalPodAutoscaler": "Config", "PodDisruptionBudget": "Config",
	"ResourceQuota": "Config", "LimitRange": "Config", "PriorityClass": "Config", "RuntimeClass": "Config",
	"PersistentVolumeClaim": "Storage", "PersistentVolume": "Storage", "StorageClass": "Storage",
	"ServiceAccount": "Access", "Role": "Access", "RoleBinding": "Access", "ClusterRole": "Access", "ClusterRoleBinding": "Access",
	"Namespace": "Cluster", "Node": "Cluster", "Event": "Cluster", "CustomResourceDefinition": "Cluster",
}

func (s *Server) handleKinds(w http.ResponseWriter, r *http.Request) {
	lists, err := s.clients.Typed.Discovery().ServerPreferredResources()
	if err != nil && len(lists) == 0 {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	var kinds []ResourceKind
	for _, l := range lists {
		gv, perr := schema.ParseGroupVersion(l.GroupVersion)
		if perr != nil {
			continue
		}
		for _, res := range l.APIResources {
			if strings.Contains(res.Name, "/") || !hasVerb(res.Verbs, "list") {
				continue
			}
			if gv.Group == "events.k8s.io" || (gv.Group == "" && res.Kind == "Binding") || res.Kind == "ComponentStatus" {
				continue
			}
			cat := kindCategory[res.Kind]
			switch {
			case cat != "":
			case gv.Group == sandboxGroup || gv.Group == extensionsGroup:
				cat = "Agent Sandbox"
			case strings.HasSuffix(gv.Group, ".k8s.io") || gv.Group == "":
				cat = "Cluster"
			default:
				cat = "Custom Resources"
			}
			kinds = append(kinds, ResourceKind{Group: gv.Group, Version: gv.Version, Resource: res.Name, Kind: res.Kind, Namespaced: res.Namespaced, Category: cat})
		}
	}
	sort.Slice(kinds, func(i, j int) bool {
		if kinds[i].Category != kinds[j].Category {
			return kinds[i].Category < kinds[j].Category
		}
		return kinds[i].Kind < kinds[j].Kind
	})
	writeJSON(w, kinds)
}

func hasVerb(verbs []string, v string) bool {
	for _, x := range verbs {
		if x == v {
			return true
		}
	}
	return false
}

func gvrFrom(r *http.Request) (schema.GroupVersionResource, error) {
	q := r.URL.Query()
	gvr := schema.GroupVersionResource{Group: q.Get("group"), Version: q.Get("version"), Resource: q.Get("resource")}
	if gvr.Version == "" || gvr.Resource == "" {
		return gvr, errors.New("version and resource are required")
	}
	return gvr, nil
}

// ResourceRow is a generic, kind-agnostic table row.
type ResourceRow struct {
	Namespace string    `json:"namespace,omitempty"`
	Name      string    `json:"name"`
	Created   time.Time `json:"created"`
	Status    string    `json:"status,omitempty"`
	Info      string    `json:"info,omitempty"`
}

func (s *Server) handleResources(w http.ResponseWriter, r *http.Request) {
	gvr, err := gvrFrom(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	ns := r.URL.Query().Get("namespace")
	var l *unstructured.UnstructuredList
	if r.URL.Query().Get("namespaced") == "true" {
		l, err = s.clients.Dynamic.Resource(gvr).Namespace(ns).List(r.Context(), metav1.ListOptions{Limit: 2000})
	} else {
		l, err = s.clients.Dynamic.Resource(gvr).List(r.Context(), metav1.ListOptions{Limit: 2000})
	}
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	rows := make([]ResourceRow, 0, len(l.Items))
	for i := range l.Items {
		u := &l.Items[i]
		status, info := summarize(u)
		rows = append(rows, ResourceRow{Namespace: u.GetNamespace(), Name: u.GetName(), Created: u.GetCreationTimestamp().Time, Status: status, Info: info})
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Namespace != rows[j].Namespace {
			return rows[i].Namespace < rows[j].Namespace
		}
		return rows[i].Name < rows[j].Name
	})
	writeJSON(w, rows)
}

// summarize extracts a status and a short info string from common shapes.
func summarize(u *unstructured.Unstructured) (string, string) {
	obj := u.Object
	switch u.GetKind() {
	case "Deployment", "StatefulSet", "ReplicaSet":
		want, _, _ := unstructured.NestedInt64(obj, "spec", "replicas")
		ready, _, _ := unstructured.NestedInt64(obj, "status", "readyReplicas")
		st := "Ready"
		if ready < want {
			st = "Progressing"
		}
		return st, fmt.Sprintf("%d/%d ready", ready, want)
	case "DaemonSet":
		want, _, _ := unstructured.NestedInt64(obj, "status", "desiredNumberScheduled")
		ready, _, _ := unstructured.NestedInt64(obj, "status", "numberReady")
		return "", fmt.Sprintf("%d/%d ready", ready, want)
	case "Service":
		t, _, _ := unstructured.NestedString(obj, "spec", "type")
		ip, _, _ := unstructured.NestedString(obj, "spec", "clusterIP")
		return t, ip
	case "Namespace", "PersistentVolumeClaim", "PersistentVolume":
		p, _, _ := unstructured.NestedString(obj, "status", "phase")
		return p, ""
	case "Secret", "ConfigMap":
		data, _, _ := unstructured.NestedMap(obj, "data")
		t, _, _ := unstructured.NestedString(obj, "type")
		return t, fmt.Sprintf("%d keys", len(data))
	case "Node":
		for _, c := range conditions(obj) {
			if c["type"] == "Ready" {
				if c["status"] == "True" {
					return "Ready", ""
				}
				return "NotReady", ""
			}
		}
	}
	for _, c := range conditions(obj) {
		if c["type"] == "Ready" || c["type"] == "Available" {
			st := "Ready"
			if c["status"] != "True" {
				st = fmt.Sprint(firstNonEmptyStr(fmt.Sprint(c["reason"]), "NotReady"))
			}
			return st, ""
		}
	}
	if p, ok, _ := unstructured.NestedString(obj, "status", "phase"); ok {
		return p, ""
	}
	return "", ""
}

func conditions(obj map[string]any) []map[string]any {
	raw, _, _ := unstructured.NestedSlice(obj, "status", "conditions")
	out := make([]map[string]any, 0, len(raw))
	for _, c := range raw {
		if m, ok := c.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func (s *Server) handleResourceYAML(w http.ResponseWriter, r *http.Request) {
	gvr, err := gvrFrom(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	q := r.URL.Query()
	var u *unstructured.Unstructured
	if ns := q.Get("namespace"); ns != "" {
		u, err = s.clients.Dynamic.Resource(gvr).Namespace(ns).Get(r.Context(), q.Get("name"), metav1.GetOptions{})
	} else {
		u, err = s.clients.Dynamic.Resource(gvr).Get(r.Context(), q.Get("name"), metav1.GetOptions{})
	}
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	unstructured.RemoveNestedField(u.Object, "metadata", "managedFields")
	if q.Get("clean") == "true" {
		// For editing: drop server-owned fields so the YAML re-applies cleanly.
		for _, f := range []string{"uid", "resourceVersion", "generation", "creationTimestamp", "selfLink"} {
			unstructured.RemoveNestedField(u.Object, "metadata", f)
		}
		unstructured.RemoveNestedField(u.Object, "metadata", "annotations", "kubectl.kubernetes.io/last-applied-configuration")
		unstructured.RemoveNestedField(u.Object, "status")
	}
	if u.GetKind() == "Secret" && q.Get("reveal") != "true" {
		for _, f := range []string{"data", "stringData"} {
			if m, ok, _ := unstructured.NestedMap(u.Object, f); ok {
				for k := range m {
					m[k] = "<hidden — click Reveal>"
				}
				_ = unstructured.SetNestedMap(u.Object, m, f)
			}
		}
	}
	b, err := yaml.Marshal(u.Object)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	w.Header().Set("Content-Type", "text/yaml; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(b)
}

func (s *Server) handleResourceDelete(w http.ResponseWriter, r *http.Request) {
	if !s.opts.EnableActions {
		writeErr(w, http.StatusForbidden, errActionsDisabled)
		return
	}
	gvr, err := gvrFrom(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	q := r.URL.Query()
	ns, name := q.Get("namespace"), q.Get("name")
	if ns != "" {
		err = s.clients.Dynamic.Resource(gvr).Namespace(ns).Delete(r.Context(), name, metav1.DeleteOptions{})
	} else {
		err = s.clients.Dynamic.Resource(gvr).Delete(r.Context(), name, metav1.DeleteOptions{})
	}
	s.audit.record("Delete", fmt.Sprintf("%s %s", gvr.Resource, joinNS(ns, name)), err)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, map[string]string{"result": "deleted"})
}

// ---- workload actions ----

var scalable = map[string]schema.GroupVersionResource{
	"deployments":  {Group: "apps", Version: "v1", Resource: "deployments"},
	"statefulsets": {Group: "apps", Version: "v1", Resource: "statefulsets"},
	"replicasets":  {Group: "apps", Version: "v1", Resource: "replicasets"},
}

var restartable = map[string]schema.GroupVersionResource{
	"deployments":  {Group: "apps", Version: "v1", Resource: "deployments"},
	"statefulsets": {Group: "apps", Version: "v1", Resource: "statefulsets"},
	"daemonsets":   {Group: "apps", Version: "v1", Resource: "daemonsets"},
}

func (s *Server) handleScale(w http.ResponseWriter, r *http.Request) {
	if !s.opts.EnableActions {
		writeErr(w, http.StatusForbidden, errActionsDisabled)
		return
	}
	gvr, ok := scalable[r.PathValue("resource")]
	if !ok {
		writeErr(w, http.StatusBadRequest, errors.New("only deployments, statefulsets and replicasets can be scaled"))
		return
	}
	var in struct {
		Replicas int32 `json:"replicas"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&in); err != nil || in.Replicas < 0 || in.Replicas > 1000 {
		writeErr(w, http.StatusBadRequest, errors.New("replicas must be between 0 and 1000"))
		return
	}
	ns, name := r.PathValue("namespace"), r.PathValue("name")
	patch := fmt.Sprintf(`{"spec":{"replicas":%d}}`, in.Replicas)
	_, err := s.clients.Dynamic.Resource(gvr).Namespace(ns).Patch(r.Context(), name, types.MergePatchType, []byte(patch), metav1.PatchOptions{FieldManager: fieldManager})
	s.audit.record(fmt.Sprintf("Scale→%d", in.Replicas), fmt.Sprintf("%s %s/%s", gvr.Resource, ns, name), err)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, map[string]any{"result": "scaled", "replicas": in.Replicas})
}

// handleRestart does what `kubectl rollout restart` does: bump a pod-template
// annotation so the controller rolls every pod.
func (s *Server) handleRestart(w http.ResponseWriter, r *http.Request) {
	if !s.opts.EnableActions {
		writeErr(w, http.StatusForbidden, errActionsDisabled)
		return
	}
	gvr, ok := restartable[r.PathValue("resource")]
	if !ok {
		writeErr(w, http.StatusBadRequest, errors.New("only deployments, statefulsets and daemonsets can be restarted"))
		return
	}
	ns, name := r.PathValue("namespace"), r.PathValue("name")
	patch := fmt.Sprintf(`{"spec":{"template":{"metadata":{"annotations":{"kubectl.kubernetes.io/restartedAt":%q}}}}}`, time.Now().Format(time.RFC3339))
	_, err := s.clients.Dynamic.Resource(gvr).Namespace(ns).Patch(r.Context(), name, types.StrategicMergePatchType, []byte(patch), metav1.PatchOptions{FieldManager: fieldManager})
	s.audit.record("RolloutRestart", fmt.Sprintf("%s %s/%s", gvr.Resource, ns, name), err)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, map[string]string{"result": "restarted"})
}

func (s *Server) handleNamespaceCreate(w http.ResponseWriter, r *http.Request) {
	if !s.opts.EnableActions {
		writeErr(w, http.StatusForbidden, errActionsDisabled)
		return
	}
	var in struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&in); err != nil || in.Name == "" {
		writeErr(w, http.StatusBadRequest, errors.New("name is required"))
		return
	}
	_, err := s.clients.Typed.CoreV1().Namespaces().Create(r.Context(), &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: in.Name}}, metav1.CreateOptions{FieldManager: fieldManager})
	s.audit.record("CreateNamespace", in.Name, err)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, map[string]string{"result": "created"})
}

// handleEvents lists recent events, newest first.
func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	l, err := s.clients.Typed.CoreV1().Events(r.URL.Query().Get("namespace")).List(r.Context(), metav1.ListOptions{Limit: 1000})
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	type row struct {
		Time      time.Time `json:"time"`
		Type      string    `json:"type"`
		Reason    string    `json:"reason"`
		Object    string    `json:"object"`
		Namespace string    `json:"namespace"`
		Message   string    `json:"message"`
		Count     int32     `json:"count"`
	}
	rows := make([]row, 0, len(l.Items))
	for _, e := range l.Items {
		t := e.LastTimestamp.Time
		if t.IsZero() {
			t = e.EventTime.Time
		}
		if t.IsZero() {
			t = e.CreationTimestamp.Time
		}
		rows = append(rows, row{Time: t, Type: e.Type, Reason: e.Reason, Namespace: e.Namespace,
			Object: e.InvolvedObject.Kind + "/" + e.InvolvedObject.Name, Message: e.Message, Count: max(e.Count, 1)})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Time.After(rows[j].Time) })
	if len(rows) > 300 {
		rows = rows[:300]
	}
	writeJSON(w, rows)
}

func joinNS(ns, name string) string {
	if ns == "" {
		return name
	}
	return ns + "/" + name
}

type contextT = context.Context

var forceApply = true
