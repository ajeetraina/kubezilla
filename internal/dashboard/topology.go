package dashboard

import (
	"context"
	"net/http"
	"sort"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// TopoNode is a vertex in the topology graph. Layer orders the columns:
// 0 Ingress, 1 Service, 2 Workload, 3 Pod, 4 Node.
type TopoNode struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name"`
	Layer     int    `json:"layer"`
	Health    string `json:"health"` // ok | warn | bad | done
	Info      string `json:"info,omitempty"`
}

// TopoEdge connects two TopoNode IDs.
type TopoEdge struct {
	From string `json:"from"`
	To   string `json:"to"`
}

const maxTopoPods = 600

func topoID(kind, ns, name string) string { return kind + "/" + ns + "/" + name }

func (s *Server) handleTopology(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	ns := r.URL.Query().Get("namespace")
	g := &graph{nodes: map[string]*TopoNode{}}

	pods, err := s.listPods(ctx, ns)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	truncated := false
	if len(pods) > maxTopoPods {
		pods, truncated = pods[:maxTopoPods], true
	}

	// ReplicaSets and Jobs are collapsed into the Deployment / CronJob that
	// owns them, so the graph shows what people actually manage.
	owners := s.ownerIndex(ctx, ns)

	for i := range pods {
		p := &pods[i]
		row := podRow(p)
		pid := g.add(TopoNode{ID: topoID("Pod", p.Namespace, p.Name), Kind: "Pod", Namespace: p.Namespace, Name: p.Name, Layer: 3, Health: row.Health, Info: row.Status})
		if p.Spec.NodeName != "" {
			nid := g.add(TopoNode{ID: topoID("Node", "", p.Spec.NodeName), Kind: "Node", Name: p.Spec.NodeName, Layer: 4, Health: "ok"})
			g.link(pid, nid)
		}
		if kind, name := topOwner(p.OwnerReferences, p.Namespace, owners); kind != "" {
			wid := g.add(TopoNode{ID: topoID(kind, p.Namespace, name), Kind: kind, Namespace: p.Namespace, Name: name, Layer: 2, Health: "ok"})
			g.link(wid, pid)
			g.worsen(wid, row.Health)
		}
	}

	svcs, err := s.clients.Typed.CoreV1().Services(ns).List(ctx, metav1.ListOptions{})
	if err == nil {
		for _, svc := range svcs.Items {
			if len(svc.Spec.Selector) == 0 {
				continue
			}
			sel := labels.SelectorFromSet(svc.Spec.Selector)
			var matched []string
			for i := range pods {
				if pods[i].Namespace == svc.Namespace && sel.Matches(labels.Set(pods[i].Labels)) {
					matched = append(matched, topoID("Pod", pods[i].Namespace, pods[i].Name))
				}
			}
			health := "ok"
			if len(matched) == 0 {
				health = "warn"
			}
			sid := g.add(TopoNode{ID: topoID("Service", svc.Namespace, svc.Name), Kind: "Service", Namespace: svc.Namespace, Name: svc.Name, Layer: 1,
				Health: health, Info: string(svc.Spec.Type)})
			// Link the service to workloads when every pod of one sits behind it,
			// otherwise straight to pods.
			for _, pid := range matched {
				if wid := g.parentOf(pid); wid != "" {
					g.link(sid, wid)
				} else {
					g.link(sid, pid)
				}
			}
		}
	}

	ings, err := s.clients.Typed.NetworkingV1().Ingresses(ns).List(ctx, metav1.ListOptions{})
	if err == nil {
		for _, ing := range ings.Items {
			iid := g.add(TopoNode{ID: topoID("Ingress", ing.Namespace, ing.Name), Kind: "Ingress", Namespace: ing.Namespace, Name: ing.Name, Layer: 0, Health: "ok"})
			if b := ing.Spec.DefaultBackend; b != nil && b.Service != nil {
				g.linkIfExists(iid, topoID("Service", ing.Namespace, b.Service.Name))
			}
			for _, rule := range ing.Spec.Rules {
				if rule.HTTP == nil {
					continue
				}
				for _, p := range rule.HTTP.Paths {
					if p.Backend.Service != nil {
						g.linkIfExists(iid, topoID("Service", ing.Namespace, p.Backend.Service.Name))
					}
				}
				if rule.Host != "" {
					g.nodes[iid].Info = rule.Host
				}
			}
		}
	}

	nodes := make([]*TopoNode, 0, len(g.nodes))
	for _, n := range g.nodes {
		nodes = append(nodes, n)
	}
	sort.Slice(nodes, func(i, j int) bool {
		if nodes[i].Layer != nodes[j].Layer {
			return nodes[i].Layer < nodes[j].Layer
		}
		return nodes[i].ID < nodes[j].ID
	})
	writeJSON(w, map[string]any{"nodes": nodes, "edges": nonNilEdges(g.edges), "truncated": truncated})
}

type graph struct {
	nodes  map[string]*TopoNode
	edges  []TopoEdge
	seen   map[TopoEdge]bool
	parent map[string]string
}

func (g *graph) add(n TopoNode) string {
	if _, ok := g.nodes[n.ID]; !ok {
		g.nodes[n.ID] = &n
	}
	return n.ID
}

func (g *graph) link(from, to string) {
	if g.seen == nil {
		g.seen, g.parent = map[TopoEdge]bool{}, map[string]string{}
	}
	e := TopoEdge{From: from, To: to}
	if g.seen[e] {
		return
	}
	g.seen[e] = true
	g.edges = append(g.edges, e)
	if f := g.nodes[from]; f != nil && f.Layer == 2 {
		g.parent[to] = from
	}
}

func (g *graph) linkIfExists(from, to string) {
	if _, ok := g.nodes[to]; ok {
		g.link(from, to)
	}
}

func (g *graph) parentOf(id string) string { return g.parent[id] }

var healthRank = map[string]int{"ok": 0, "done": 0, "warn": 1, "bad": 2}

func (g *graph) worsen(id, h string) {
	if n := g.nodes[id]; n != nil && healthRank[h] > healthRank[n.Health] {
		n.Health = h
	}
}

func nonNilEdges(e []TopoEdge) []TopoEdge {
	if e == nil {
		return []TopoEdge{}
	}
	return e
}

// ownerIndex maps "Kind/ns/name" of intermediate owners (ReplicaSet, Job) to
// their own controller, so pods can be attributed to the top-level workload.
func (s *Server) ownerIndex(ctx context.Context, ns string) map[string]metav1.OwnerReference {
	idx := map[string]metav1.OwnerReference{}
	add := func(kind string, items []metav1.Object) {
		for _, o := range items {
			if ref := metav1.GetControllerOf(o); ref != nil {
				idx[topoID(kind, o.GetNamespace(), o.GetName())] = *ref
			}
		}
	}
	if rs, err := s.clients.Typed.AppsV1().ReplicaSets(ns).List(ctx, metav1.ListOptions{}); err == nil {
		objs := make([]metav1.Object, len(rs.Items))
		for i := range rs.Items {
			objs[i] = &rs.Items[i]
		}
		add("ReplicaSet", objs)
	}
	if jobs, err := s.clients.Typed.BatchV1().Jobs(ns).List(ctx, metav1.ListOptions{}); err == nil {
		objs := make([]metav1.Object, len(jobs.Items))
		for i := range jobs.Items {
			objs[i] = &jobs.Items[i]
		}
		add("Job", objs)
	}
	return idx
}

func topOwner(refs []metav1.OwnerReference, ns string, idx map[string]metav1.OwnerReference) (string, string) {
	var ref *metav1.OwnerReference
	for i := range refs {
		if refs[i].Controller != nil && *refs[i].Controller {
			ref = &refs[i]
		}
	}
	if ref == nil && len(refs) > 0 {
		ref = &refs[0]
	}
	// Static (mirror) pods are "owned" by their Node; that is not a workload.
	if ref == nil || ref.Kind == "Node" {
		return "", ""
	}
	kind, name := ref.Kind, ref.Name
	for depth := 0; depth < 3; depth++ {
		up, ok := idx[topoID(kind, ns, name)]
		if !ok {
			break
		}
		kind, name = up.Kind, up.Name
	}
	return kind, name
}

// ---- metrics ----

var (
	nodeMetricsGVR = schema.GroupVersionResource{Group: "metrics.k8s.io", Version: "v1beta1", Resource: "nodes"}
	podMetricsGVR  = schema.GroupVersionResource{Group: "metrics.k8s.io", Version: "v1beta1", Resource: "pods"}
)

type usage struct {
	Namespace string  `json:"namespace,omitempty"`
	Name      string  `json:"name"`
	CPU       int64   `json:"cpuMilli"`
	Memory    int64   `json:"memoryBytes"`
	CPUCap    int64   `json:"cpuCapMilli,omitempty"`
	MemCap    int64   `json:"memoryCapBytes,omitempty"`
	CPUPct    float64 `json:"cpuPct,omitempty"`
	MemPct    float64 `json:"memPct,omitempty"`
}

// handleMetrics returns node and top-pod usage from metrics-server, or
// available=false when it is not installed.
func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	ns := r.URL.Query().Get("namespace")
	nm, err := s.clients.Dynamic.Resource(nodeMetricsGVR).List(ctx, metav1.ListOptions{})
	if err != nil {
		writeJSON(w, map[string]any{"available": false, "hint": "Install metrics-server to see CPU and memory: kubectl apply -f https://github.com/kubernetes-sigs/metrics-server/releases/latest/download/components.yaml (on kind, add --kubelet-insecure-tls)"})
		return
	}
	caps := map[string]corev1.ResourceList{}
	if nodes, err := s.clients.Typed.CoreV1().Nodes().List(ctx, metav1.ListOptions{}); err == nil {
		for _, n := range nodes.Items {
			caps[n.Name] = n.Status.Allocatable
		}
	}
	var nodes []usage
	for i := range nm.Items {
		u := usageOf(&nm.Items[i], "usage")
		if c, ok := caps[u.Name]; ok {
			u.CPUCap, u.MemCap = c.Cpu().MilliValue(), c.Memory().Value()
			if u.CPUCap > 0 {
				u.CPUPct = 100 * float64(u.CPU) / float64(u.CPUCap)
			}
			if u.MemCap > 0 {
				u.MemPct = 100 * float64(u.Memory) / float64(u.MemCap)
			}
		}
		nodes = append(nodes, u)
	}
	var pods []usage
	if pm, err := s.clients.Dynamic.Resource(podMetricsGVR).Namespace(ns).List(ctx, metav1.ListOptions{}); err == nil {
		for i := range pm.Items {
			pods = append(pods, podUsage(&pm.Items[i]))
		}
	}
	sort.Slice(pods, func(i, j int) bool { return pods[i].CPU > pods[j].CPU })
	if len(pods) > 15 {
		pods = pods[:15]
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].Name < nodes[j].Name })
	writeJSON(w, map[string]any{"available": true, "nodes": nodes, "pods": pods})
}

func usageOf(u *unstructured.Unstructured, field string) usage {
	out := usage{Namespace: u.GetNamespace(), Name: u.GetName()}
	m, _, _ := unstructured.NestedStringMap(u.Object, field)
	out.CPU, out.Memory = parseCPU(m["cpu"]), parseMem(m["memory"])
	return out
}

func podUsage(u *unstructured.Unstructured) usage {
	out := usage{Namespace: u.GetNamespace(), Name: u.GetName()}
	cs, _, _ := unstructured.NestedSlice(u.Object, "containers")
	for _, c := range cs {
		cm, ok := c.(map[string]any)
		if !ok {
			continue
		}
		m, _, _ := unstructured.NestedStringMap(cm, "usage")
		out.CPU += parseCPU(m["cpu"])
		out.Memory += parseMem(m["memory"])
	}
	return out
}

func parseCPU(s string) int64 {
	if s == "" {
		return 0
	}
	q, err := resource.ParseQuantity(s)
	if err != nil {
		return 0
	}
	return q.MilliValue()
}

func parseMem(s string) int64 {
	if s == "" {
		return 0
	}
	q, err := resource.ParseQuantity(s)
	if err != nil {
		return 0
	}
	return q.Value()
}
