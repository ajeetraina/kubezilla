package dashboard

import (
	"context"
	"sort"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/dynamic"
)

// Agent Sandbox (https://agent-sandbox.sigs.k8s.io) API groups. Versions are
// discovered at runtime because the SIG API is moving from v1alpha1 to v1beta1.
const (
	sandboxGroup    = "agents.x-k8s.io"
	extensionsGroup = "extensions.agents.x-k8s.io"
)

// AgentAPI reports which Agent Sandbox APIs the cluster serves.
type AgentAPI struct {
	Installed         bool   `json:"installed"`
	CoreVersion       string `json:"coreVersion,omitempty"`
	ExtensionsVersion string `json:"extensionsVersion,omitempty"`
}

func discoverAgentAPI(d discovery.DiscoveryInterface) AgentAPI {
	groups, err := d.ServerGroups()
	if err != nil || groups == nil {
		return AgentAPI{}
	}
	var a AgentAPI
	for _, g := range groups.Groups {
		switch g.Name {
		case sandboxGroup:
			a.CoreVersion = g.PreferredVersion.Version
			a.Installed = true
		case extensionsGroup:
			a.ExtensionsVersion = g.PreferredVersion.Version
		}
	}
	return a
}

// SandboxRow summarises one Agent Sandbox and the pod running it.
type SandboxRow struct {
	Namespace  string    `json:"namespace"`
	Name       string    `json:"name"`
	Created    time.Time `json:"created"`
	Ready      string    `json:"ready"` // True | False | Unknown
	Reason     string    `json:"reason,omitempty"`
	Message    string    `json:"message,omitempty"`
	Replicas   *int64    `json:"replicas,omitempty"`
	Service    string    `json:"service,omitempty"`
	Isolation  string    `json:"isolation"`
	Privileged bool      `json:"privileged"`
	Pod        *PodRow   `json:"pod,omitempty"`
	Warnings   []string  `json:"warnings,omitempty"`
	// Expires is spec.shutdownTime; Mode is spec.operatingMode.
	Expires *time.Time `json:"expires,omitempty"`
	Mode    string     `json:"mode,omitempty"`
	// Network and Template are set for sandboxes made in Sandbox Studio.
	Network  string `json:"network,omitempty"`
	Template string `json:"template,omitempty"`
	Managed  bool   `json:"managed"`
}

// ObjectRow is a generic row for claims, templates and warm pools.
type ObjectRow struct {
	Namespace string    `json:"namespace"`
	Name      string    `json:"name"`
	Created   time.Time `json:"created"`
	Ready     string    `json:"ready,omitempty"`
	Reason    string    `json:"reason,omitempty"`
}

// AgentsView is everything the Agents tab shows.
type AgentsView struct {
	API       AgentAPI     `json:"api"`
	Sandboxes []SandboxRow `json:"sandboxes"`
	Claims    []ObjectRow  `json:"claims"`
	Templates []ObjectRow  `json:"templates"`
	WarmPools []ObjectRow  `json:"warmPools"`
	Errors    []string     `json:"errors,omitempty"`
}

func listAgents(ctx context.Context, dyn dynamic.Interface, api AgentAPI, namespace string, pods []corev1.Pod) AgentsView {
	view := AgentsView{API: api, Sandboxes: []SandboxRow{}, Claims: []ObjectRow{}, Templates: []ObjectRow{}, WarmPools: []ObjectRow{}}
	if !api.Installed {
		return view
	}

	byUID := map[string]*corev1.Pod{}
	byName := map[string]*corev1.Pod{}
	for i := range pods {
		p := &pods[i]
		for _, ref := range p.OwnerReferences {
			if ref.Kind == "Sandbox" {
				byUID[string(ref.UID)] = p
			}
		}
		byName[p.Namespace+"/"+p.Name] = p
	}

	sandboxes, err := list(ctx, dyn, schema.GroupVersionResource{Group: sandboxGroup, Version: api.CoreVersion, Resource: "sandboxes"}, namespace)
	if err != nil {
		view.Errors = append(view.Errors, "sandboxes: "+err.Error())
	}
	for i := range sandboxes {
		u := &sandboxes[i]
		pod := byUID[string(u.GetUID())]
		if pod == nil {
			pod = byName[u.GetNamespace()+"/"+u.GetName()]
		}
		view.Sandboxes = append(view.Sandboxes, sandboxRow(u, pod))
	}

	if api.ExtensionsVersion != "" {
		ext := func(resource string) []ObjectRow {
			items, err := list(ctx, dyn, schema.GroupVersionResource{Group: extensionsGroup, Version: api.ExtensionsVersion, Resource: resource}, namespace)
			if err != nil {
				view.Errors = append(view.Errors, resource+": "+err.Error())
			}
			rows := []ObjectRow{}
			for i := range items {
				rows = append(rows, objectRow(&items[i]))
			}
			return rows
		}
		view.Claims = ext("sandboxclaims")
		view.Templates = ext("sandboxtemplates")
		view.WarmPools = ext("sandboxwarmpools")
	}
	return view
}

func list(ctx context.Context, dyn dynamic.Interface, gvr schema.GroupVersionResource, namespace string) ([]unstructured.Unstructured, error) {
	l, err := dyn.Resource(gvr).Namespace(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	items := l.Items
	sort.Slice(items, func(i, j int) bool {
		if items[i].GetNamespace() != items[j].GetNamespace() {
			return items[i].GetNamespace() < items[j].GetNamespace()
		}
		return items[i].GetName() < items[j].GetName()
	})
	return items, nil
}

func sandboxRow(u *unstructured.Unstructured, pod *corev1.Pod) SandboxRow {
	row := SandboxRow{
		Namespace: u.GetNamespace(),
		Name:      u.GetName(),
		Created:   u.GetCreationTimestamp().Time,
		Ready:     "Unknown",
	}
	row.Ready, row.Reason, row.Message = readyCondition(u)
	if v, _, _ := unstructured.NestedString(u.Object, "spec", "shutdownTime"); v != "" {
		if t, err := time.Parse(time.RFC3339, v); err == nil {
			row.Expires = &t
		}
	}
	row.Mode, _, _ = unstructured.NestedString(u.Object, "spec", "operatingMode")
	labels := u.GetLabels()
	row.Managed = labels[labelManagedBy] == "kubezilla"
	row.Network, row.Template = labels[labelNetwork], labels[labelTemplate]
	if r, found, _ := unstructured.NestedInt64(u.Object, "spec", "replicas"); found {
		row.Replicas = &r
	}
	if fqdn, _, _ := unstructured.NestedString(u.Object, "status", "serviceFQDN"); fqdn != "" {
		row.Service = fqdn
	} else if svc, _, _ := unstructured.NestedString(u.Object, "status", "service"); svc != "" {
		row.Service = svc
	}

	if pod != nil {
		pr := podRow(pod)
		row.Pod = &pr
		row.Isolation, row.Privileged = pr.Isolation, pr.Privileged
	} else if spec := templatePodSpec(u); spec != nil {
		row.Isolation, row.Privileged = isolationOf(spec)
	} else {
		row.Isolation = "unknown"
	}

	if row.Privileged {
		row.Warnings = append(row.Warnings, "Privileged pod: an escape lands on the node. Run it on a dedicated node pool.")
	}
	if row.Isolation == "runc" {
		row.Warnings = append(row.Warnings, "No kernel isolation: set a gVisor or Kata runtimeClassName.")
	}
	return row
}

func templatePodSpec(u *unstructured.Unstructured) *corev1.PodSpec {
	m, found, err := unstructured.NestedMap(u.Object, "spec", "podTemplate", "spec")
	if !found || err != nil {
		return nil
	}
	var spec corev1.PodSpec
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(m, &spec); err != nil {
		return nil
	}
	return &spec
}

func objectRow(u *unstructured.Unstructured) ObjectRow {
	row := ObjectRow{Namespace: u.GetNamespace(), Name: u.GetName(), Created: u.GetCreationTimestamp().Time}
	if _, found, _ := unstructured.NestedSlice(u.Object, "status", "conditions"); found {
		row.Ready, row.Reason, _ = readyCondition(u)
	}
	return row
}

// readyCondition returns the status, reason and message of the Ready condition.
func readyCondition(u *unstructured.Unstructured) (string, string, string) {
	conds, _, _ := unstructured.NestedSlice(u.Object, "status", "conditions")
	for _, c := range conds {
		m, ok := c.(map[string]interface{})
		if !ok || m["type"] != "Ready" {
			continue
		}
		s, _ := m["status"].(string)
		r, _ := m["reason"].(string)
		msg, _ := m["message"].(string)
		return s, r, msg
	}
	return "Unknown", "", ""
}
