// Package aibom builds an AI bill of materials for a cluster: every agent,
// model server, MCP server, hosted-LLM client and GPU workload running in it,
// with the evidence each was detected by.
//
// Detection is read-only and never reads secret values. Hosted-LLM clients are
// recognised by environment variable NAMES and by the names of the Secrets
// and ConfigMaps they load; the only env values inspected are *_BASE_URL /
// *_ENDPOINT style URLs, and of those only the host is reported.
package aibom

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/ajeetraina/kubezilla/internal/kube"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/dynamic"
)

// Category is what kind of AI component an item is.
type Category string

// Categories, in priority order: a workload is filed under the first one it
// matches, and the rest of what was found is kept as evidence.
const (
	CategoryAgent       Category = "agent"
	CategoryModelServer Category = "model-server"
	CategoryMCPServer   Category = "mcp-server"
	CategoryLLMClient   Category = "llm-client"
	CategoryGPU         Category = "gpu-workload"
)

// Categories lists every category in display order.
var Categories = []Category{CategoryAgent, CategoryModelServer, CategoryMCPServer, CategoryLLMClient, CategoryGPU}

// Title is a human label for the category.
func (c Category) Title() string {
	switch c {
	case CategoryAgent:
		return "Agent sandboxes"
	case CategoryModelServer:
		return "Model servers"
	case CategoryMCPServer:
		return "MCP servers"
	case CategoryLLMClient:
		return "Hosted LLM API clients"
	case CategoryGPU:
		return "Other GPU workloads"
	}
	return string(c)
}

// Image is a container image, with its digest when the kubelet reported one.
type Image struct {
	Ref    string `json:"ref"`
	Digest string `json:"digest,omitempty"`
}

// Item is one AI component: a workload (pods are folded into their owning
// Deployment / StatefulSet / ...) or a custom resource.
type Item struct {
	Category  Category `json:"category"`
	Kind      string   `json:"kind"`
	Namespace string   `json:"namespace"`
	Name      string   `json:"name"`
	// Owner is the controlling workload, e.g. "Deployment/vllm".
	Owner string `json:"owner,omitempty"`
	// Framework is the detected server or agent runtime, e.g. "vLLM".
	Framework string `json:"framework,omitempty"`
	// Model is the served model, when it is visible in args or the CR spec.
	Model    string  `json:"model,omitempty"`
	Images   []Image `json:"images"`
	Replicas int     `json:"replicas,omitempty"`
	// GPUs is the total GPUs requested across all replicas.
	GPUs int64 `json:"gpus,omitempty"`
	// Isolation is the runtimeClassName, or "runc" when none is set.
	Isolation string `json:"isolation,omitempty"`
	// Providers are hosted LLM APIs the workload is configured to call.
	Providers []string `json:"providers,omitempty"`
	Evidence  []string `json:"evidence"`
}

// Inventory is the full AI-BOM for a scope.
type Inventory struct {
	GeneratedAt time.Time        `json:"generatedAt"`
	Cluster     string           `json:"cluster,omitempty"`
	Namespace   string           `json:"namespace,omitempty"`
	Items       []Item           `json:"items"`
	Summary     map[Category]int `json:"summary"`
	// LLMClients counts items (of any category) that call a hosted LLM API.
	LLMClients int `json:"llmClients"`
	// GPUs is the total GPUs requested by every item.
	GPUs   int64    `json:"gpus"`
	Errors []string `json:"errors,omitempty"`
}

// CRD-backed AI APIs, listed only when the cluster serves them.
var (
	gvSandbox = schema.GroupVersion{Group: "agents.x-k8s.io"}
	gvKServe  = schema.GroupVersion{Group: "serving.kserve.io"}
	gvRay     = schema.GroupVersion{Group: "ray.io"}
)

// Scan inventories AI components in namespace ("" for all namespaces).
func Scan(ctx context.Context, clients *kube.Clients, namespace string) (Inventory, error) {
	inv := Inventory{GeneratedAt: time.Now().UTC(), Namespace: namespace, Items: []Item{}, Summary: map[Category]int{}}
	if clients.Config != nil {
		inv.Cluster = clients.Config.Host
	}

	pods, err := clients.Typed.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return inv, fmt.Errorf("list pods: %w", err)
	}
	owners := newOwnerResolver(ctx, clients, namespace, &inv)

	var crItems []*crItem
	served := servedResources(clients.Typed.Discovery())
	if clients.Dynamic != nil {
		crItems = append(crItems, scanSandboxes(ctx, clients.Dynamic, served, namespace, &inv)...)
		crItems = append(crItems, scanKServe(ctx, clients.Dynamic, served, namespace, &inv)...)
		crItems = append(crItems, scanRay(ctx, clients.Dynamic, served, namespace, &inv)...)
	}

	// Pods that belong to a custom resource are folded into it.
	workloads := map[string]*Item{}
	var order []string
	for i := range pods.Items {
		p := &pods.Items[i]
		if p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
			continue
		}
		d := detectPod(p)
		if cr := matchCR(crItems, p); cr != nil {
			cr.attach(p, d)
			continue
		}
		cat, ok := d.category()
		if !ok {
			continue
		}
		kind, name := owners.resolve(p)
		key := string(cat) + "|" + p.Namespace + "|" + kind + "|" + name
		it := workloads[key]
		if it == nil {
			it = &Item{Category: cat, Kind: kind, Namespace: p.Namespace, Name: name, Images: []Image{}, Evidence: []string{}}
			if kind != "Pod" {
				it.Owner = kind + "/" + name
			}
			workloads[key] = it
			order = append(order, key)
		}
		it.merge(p, d)
	}

	for _, cr := range crItems {
		inv.Items = append(inv.Items, cr.finish())
	}
	for _, k := range order {
		inv.Items = append(inv.Items, *workloads[k])
	}

	sort.SliceStable(inv.Items, func(i, j int) bool {
		a, b := inv.Items[i], inv.Items[j]
		if a.Category != b.Category {
			return categoryRank(a.Category) < categoryRank(b.Category)
		}
		if a.Namespace != b.Namespace {
			return a.Namespace < b.Namespace
		}
		return a.Name < b.Name
	})
	for _, it := range inv.Items {
		inv.Summary[it.Category]++
		inv.GPUs += it.GPUs
		if len(it.Providers) > 0 {
			inv.LLMClients++
		}
	}
	return inv, nil
}

func categoryRank(c Category) int {
	for i, x := range Categories {
		if x == c {
			return i
		}
	}
	return len(Categories)
}

// merge folds one pod (a replica) into a workload item.
func (it *Item) merge(p *corev1.Pod, d detection) {
	it.Replicas++
	it.GPUs += d.gpus
	if it.Framework == "" {
		it.Framework = d.framework
	}
	if it.Model == "" {
		it.Model = d.model
	}
	if it.Isolation == "" {
		it.Isolation = isolation(&p.Spec)
	}
	it.Images = addImages(it.Images, podImages(p))
	it.Providers = addUnique(it.Providers, d.providers...)
	it.Evidence = addUnique(it.Evidence, d.evidence...)
}

func addUnique(list []string, vals ...string) []string {
	for _, v := range vals {
		found := false
		for _, x := range list {
			if x == v {
				found = true
				break
			}
		}
		if !found {
			list = append(list, v)
		}
	}
	return list
}

func addImages(list []Image, imgs []Image) []Image {
	for _, im := range imgs {
		found := false
		for i, x := range list {
			if x.Ref == im.Ref {
				found = true
				if x.Digest == "" {
					list[i].Digest = im.Digest
				}
				break
			}
		}
		if !found {
			list = append(list, im)
		}
	}
	return list
}

func isolation(spec *corev1.PodSpec) string {
	if spec.RuntimeClassName != nil && *spec.RuntimeClassName != "" {
		return *spec.RuntimeClassName
	}
	return "runc"
}

// podImages lists the pod's container images, taking digests from the
// kubelet-reported imageID when the spec doesn't pin one.
func podImages(p *corev1.Pod) []Image {
	ids := map[string]string{}
	for _, cs := range append(append([]corev1.ContainerStatus{}, p.Status.InitContainerStatuses...), p.Status.ContainerStatuses...) {
		ids[cs.Name] = digestOf(cs.ImageID)
	}
	var out []Image
	for _, c := range append(append([]corev1.Container{}, p.Spec.InitContainers...), p.Spec.Containers...) {
		im := Image{Ref: c.Image, Digest: digestOf(c.Image)}
		if im.Digest == "" {
			im.Digest = ids[c.Name]
		}
		out = append(out, im)
	}
	return out
}

func digestOf(s string) string {
	if i := strings.Index(s, "@sha256:"); i >= 0 {
		return s[i+1:]
	}
	if strings.HasPrefix(s, "sha256:") {
		return s
	}
	return ""
}

// ---- owners ----

type ownerResolver struct {
	rsOwner map[string]string // ns/rs -> Deployment name
}

func newOwnerResolver(ctx context.Context, clients *kube.Clients, namespace string, inv *Inventory) *ownerResolver {
	r := &ownerResolver{rsOwner: map[string]string{}}
	rss, err := clients.Typed.AppsV1().ReplicaSets(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		inv.Errors = append(inv.Errors, "replicasets: "+err.Error())
		return r
	}
	for i := range rss.Items {
		rs := &rss.Items[i]
		if ref := metav1.GetControllerOf(rs); ref != nil && ref.Kind == "Deployment" {
			r.rsOwner[rs.Namespace+"/"+rs.Name] = ref.Name
		}
	}
	return r
}

// resolve returns the top-level workload that owns the pod.
func (r *ownerResolver) resolve(p *corev1.Pod) (kind, name string) {
	ref := metav1.GetControllerOf(p)
	if ref == nil {
		return "Pod", p.Name
	}
	if ref.Kind == "ReplicaSet" {
		if d, ok := r.rsOwner[p.Namespace+"/"+ref.Name]; ok {
			return "Deployment", d
		}
	}
	return ref.Kind, ref.Name
}

// ---- custom resources ----

// served maps "group" to its preferred version and the resources it serves.
type served map[string]struct {
	version   string
	resources map[string]bool
}

func servedResources(d discovery.DiscoveryInterface) served {
	out := served{}
	groups, err := d.ServerGroups()
	if err != nil || groups == nil {
		return out
	}
	for _, g := range groups.Groups {
		switch g.Name {
		case gvSandbox.Group, gvKServe.Group, gvRay.Group:
		default:
			continue
		}
		v := g.PreferredVersion.Version
		if v == "" && len(g.Versions) > 0 {
			v = g.Versions[0].Version
		}
		res := map[string]bool{}
		if l, err := d.ServerResourcesForGroupVersion(g.Name + "/" + v); err == nil {
			for _, r := range l.APIResources {
				res[r.Name] = true
			}
		}
		out[g.Name] = struct {
			version   string
			resources map[string]bool
		}{v, res}
	}
	return out
}

func (s served) gvr(group, resource string) (schema.GroupVersionResource, bool) {
	g, ok := s[group]
	if !ok || !g.resources[resource] {
		return schema.GroupVersionResource{}, false
	}
	return schema.GroupVersionResource{Group: group, Version: g.version, Resource: resource}, true
}

// crItem is an inventory item backed by a custom resource; pods it owns are
// attached to it instead of being listed on their own.
type crItem struct {
	item    Item
	uid     string
	match   func(p *corev1.Pod) bool
	hasPods bool
}

// attach folds a pod into the CR item. The CR's category wins; what the pod
// itself was detected as stays as evidence.
func (c *crItem) attach(p *corev1.Pod, d detection) {
	if !c.hasPods {
		c.item.Isolation = "" // the running pod's isolation beats the template's
	}
	c.hasPods = true
	c.item.merge(p, d)
}

func (c *crItem) finish() Item {
	if !c.hasPods && c.item.Isolation == "" {
		c.item.Isolation = "unknown"
	}
	return c.item
}

func matchCR(crs []*crItem, p *corev1.Pod) *crItem {
	for _, c := range crs {
		if c.uid != "" {
			for _, ref := range p.OwnerReferences {
				if string(ref.UID) == c.uid {
					return c
				}
			}
		}
		if c.match != nil && c.match(p) {
			return c
		}
	}
	return nil
}

func listCR(ctx context.Context, dyn dynamic.Interface, gvr schema.GroupVersionResource, namespace string, cluster bool, inv *Inventory) []unstructured.Unstructured {
	var (
		l   *unstructured.UnstructuredList
		err error
	)
	if cluster {
		l, err = dyn.Resource(gvr).List(ctx, metav1.ListOptions{})
	} else {
		l, err = dyn.Resource(gvr).Namespace(namespace).List(ctx, metav1.ListOptions{})
	}
	if err != nil {
		inv.Errors = append(inv.Errors, gvr.Resource+"."+gvr.Group+": "+err.Error())
		return nil
	}
	return l.Items
}

func newCRItem(cat Category, u *unstructured.Unstructured, framework string, evidence ...string) *crItem {
	return &crItem{
		uid: string(u.GetUID()),
		item: Item{
			Category: cat, Kind: u.GetKind(), Namespace: u.GetNamespace(), Name: u.GetName(),
			Framework: framework, Images: []Image{}, Evidence: evidence,
		},
	}
}

func scanSandboxes(ctx context.Context, dyn dynamic.Interface, s served, namespace string, inv *Inventory) []*crItem {
	gvr, ok := s.gvr(gvSandbox.Group, "sandboxes")
	if !ok {
		return nil
	}
	var out []*crItem
	for _, u := range listCR(ctx, dyn, gvr, namespace, false, inv) {
		u := u
		if u.GetKind() == "" {
			u.SetKind("Sandbox")
		}
		c := newCRItem(CategoryAgent, &u, "Agent Sandbox", "custom resource "+gvr.Resource+"."+gvr.Group+"/"+gvr.Version)
		ns, name := u.GetNamespace(), u.GetName()
		c.match = func(p *corev1.Pod) bool { return p.Namespace == ns && p.Name == name }
		// Without a pod yet, read images and isolation from the pod template.
		if spec := podTemplate(u.Object, "spec", "podTemplate", "spec"); spec != nil {
			c.item.Isolation = isolation(spec)
			for _, ct := range spec.Containers {
				c.item.Images = addImages(c.item.Images, []Image{{Ref: ct.Image, Digest: digestOf(ct.Image)}})
			}
		}
		out = append(out, c)
	}
	return out
}

func scanKServe(ctx context.Context, dyn dynamic.Interface, s served, namespace string, inv *Inventory) []*crItem {
	var out []*crItem
	if gvr, ok := s.gvr(gvKServe.Group, "inferenceservices"); ok {
		for _, u := range listCR(ctx, dyn, gvr, namespace, false, inv) {
			u := u
			if u.GetKind() == "" {
				u.SetKind("InferenceService")
			}
			c := newCRItem(CategoryModelServer, &u, "KServe", "custom resource "+gvr.Resource+"."+gvr.Group+"/"+gvr.Version)
			format, _, _ := unstructured.NestedString(u.Object, "spec", "predictor", "model", "modelFormat", "name")
			uri, _, _ := unstructured.NestedString(u.Object, "spec", "predictor", "model", "storageUri")
			if rt, _, _ := unstructured.NestedString(u.Object, "spec", "predictor", "model", "runtime"); rt != "" {
				c.item.Evidence = append(c.item.Evidence, "runtime "+rt)
			}
			if format != "" {
				c.item.Framework = "KServe (" + format + ")"
			}
			c.item.Model = redactURI(uri)
			ns, name := u.GetNamespace(), u.GetName()
			c.match = func(p *corev1.Pod) bool {
				return p.Namespace == ns && p.Labels["serving.kserve.io/inferenceservice"] == name
			}
			out = append(out, c)
		}
	}
	runtimes := func(resource string, cluster bool) {
		gvr, ok := s.gvr(gvKServe.Group, resource)
		if !ok {
			return
		}
		for _, u := range listCR(ctx, dyn, gvr, namespace, cluster, inv) {
			u := u
			if u.GetKind() == "" {
				if cluster {
					u.SetKind("ClusterServingRuntime")
				} else {
					u.SetKind("ServingRuntime")
				}
			}
			c := newCRItem(CategoryModelServer, &u, "KServe serving runtime", "custom resource "+gvr.Resource+"."+gvr.Group+"/"+gvr.Version)
			c.item.Isolation = "n/a (template)"
			if formats, _, _ := unstructured.NestedSlice(u.Object, "spec", "supportedModelFormats"); len(formats) > 0 {
				var names []string
				for _, f := range formats {
					if m, ok := f.(map[string]interface{}); ok {
						if n, _ := m["name"].(string); n != "" {
							names = append(names, n)
						}
					}
				}
				if len(names) > 0 {
					c.item.Evidence = append(c.item.Evidence, "model formats "+strings.Join(names, ", "))
				}
			}
			if cs, _, _ := unstructured.NestedSlice(u.Object, "spec", "containers"); len(cs) > 0 {
				for _, ct := range cs {
					if m, ok := ct.(map[string]interface{}); ok {
						if img, _ := m["image"].(string); img != "" {
							c.item.Images = addImages(c.item.Images, []Image{{Ref: img, Digest: digestOf(img)}})
						}
					}
				}
			}
			c.match = func(*corev1.Pod) bool { return false } // runtimes are templates: no pods of their own
			c.uid = ""
			out = append(out, c)
		}
	}
	runtimes("servingruntimes", false)
	if namespace == "" {
		runtimes("clusterservingruntimes", true)
	}
	return out
}

func scanRay(ctx context.Context, dyn dynamic.Interface, s served, namespace string, inv *Inventory) []*crItem {
	gvr, ok := s.gvr(gvRay.Group, "rayservices")
	if !ok {
		return nil
	}
	var out []*crItem
	for _, u := range listCR(ctx, dyn, gvr, namespace, false, inv) {
		u := u
		if u.GetKind() == "" {
			u.SetKind("RayService")
		}
		c := newCRItem(CategoryModelServer, &u, "Ray Serve (KubeRay)", "custom resource "+gvr.Resource+"."+gvr.Group+"/"+gvr.Version)
		ns, name := u.GetNamespace(), u.GetName()
		// KubeRay names the RayCluster "<rayservice>-<suffix>" and labels its pods.
		c.match = func(p *corev1.Pod) bool {
			if p.Namespace != ns {
				return false
			}
			if p.Labels["ray.io/originated-from-cr-name"] == name {
				return true
			}
			cl := p.Labels["ray.io/cluster"]
			return cl == name || strings.HasPrefix(cl, name+"-")
		}
		if spec := podTemplate(u.Object, "spec", "rayClusterConfig", "headGroupSpec", "template", "spec"); spec != nil {
			for _, ct := range spec.Containers {
				c.item.Images = addImages(c.item.Images, []Image{{Ref: ct.Image, Digest: digestOf(ct.Image)}})
			}
		}
		out = append(out, c)
	}
	return out
}

func podTemplate(obj map[string]interface{}, fields ...string) *corev1.PodSpec {
	m, found, err := unstructured.NestedMap(obj, fields...)
	if !found || err != nil {
		return nil
	}
	var spec corev1.PodSpec
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(m, &spec); err != nil {
		return nil
	}
	return &spec
}

// redactURI drops credentials and query strings from a model storage URI.
func redactURI(uri string) string {
	if uri == "" {
		return ""
	}
	if i := strings.Index(uri, "?"); i >= 0 {
		uri = uri[:i]
	}
	if i := strings.Index(uri, "://"); i >= 0 {
		rest := uri[i+3:]
		if at := strings.Index(rest, "@"); at >= 0 && (strings.Index(rest, "/") < 0 || at < strings.Index(rest, "/")) {
			uri = uri[:i+3] + rest[at+1:]
		}
	}
	return uri
}
