package dashboard

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"sort"
	"time"

	"github.com/ajeetraina/kubezilla/internal/governance"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// ---- templates, warm pools and claims (Agent Sandbox extensions) ----

const maxWarmPoolReplicas = 20

func (s *Server) extensionsVersion(w http.ResponseWriter, r *http.Request) (string, bool) {
	api := discoverAgentAPI(s.kc(r.Context()).Typed.Discovery())
	if api.ExtensionsVersion == "" {
		writeErr(w, http.StatusFailedDependency, errors.New("the Agent Sandbox extensions (templates, warm pools, claims) are not installed. Install them with: kubectl apply -f https://github.com/kubernetes-sigs/agent-sandbox/releases/latest/download/sandbox-with-extensions.yaml"))
		return "", false
	}
	return api.ExtensionsVersion, true
}

// compileTemplate turns a Studio form into a SandboxTemplate. The extensions
// controller creates the NetworkPolicy for every sandbox claimed from it.
func compileTemplate(version string, in studioRequest, iso isolation) *unstructured.Unstructured {
	pod := sandboxPodTemplate(in, iso)
	spec := map[string]any{"podTemplate": pod}
	if ingress, egress, ok := networkPolicyRules(in.Network); ok {
		spec["networkPolicy"] = map[string]any{"ingress": ingress, "egress": egress}
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": extensionsGroup + "/" + version,
		"kind":       "SandboxTemplate",
		"metadata": map[string]any{"name": in.Name, "namespace": in.Namespace,
			"labels": map[string]any{labelManagedBy: "kubezilla", labelTemplate: in.Template, labelNetwork: in.Network}},
		"spec": spec,
	}}
}

// handleStudioSaveTemplate saves the form as a reusable SandboxTemplate.
func (s *Server) handleStudioSaveTemplate(w http.ResponseWriter, r *http.Request) {
	var in studioRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if err := s.normalize(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	target := fmt.Sprintf("sandboxtemplates %s/%s", in.Namespace, in.Name)
	iso := s.detectIsolation(r.Context())
	if d := s.decide(in, iso); !d.Allowed {
		s.recordAudit(r.Context(), "SaveSandboxTemplate", target, d.Err())
		writeErr(w, http.StatusForbidden, d.Err())
		return
	}
	version, ok := s.extensionsVersion(w, r)
	if !ok {
		return
	}
	t := compileTemplate(version, in, iso)
	if in.DryRun {
		writeJSON(w, map[string]any{"yaml": toYAML(t)})
		return
	}
	if !s.allow(w, r, governance.ActionSandboxCreate, target) {
		return
	}
	_, err := ssa(r.Context(), s, extGVR(version, "sandboxtemplates"), t, false)
	s.recordAudit(r.Context(), "SaveSandboxTemplate", target, err)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, map[string]any{"namespace": in.Namespace, "name": in.Name, "yaml": toYAML(t)})
}

// handleStudioWarmPool keeps N sandboxes from a template ready to claim.
func (s *Server) handleStudioWarmPool(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Namespace string `json:"namespace"`
		Name      string `json:"name"`
		Template  string `json:"template"`
		Replicas  int32  `json:"replicas"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&in); err != nil || in.Template == "" {
		writeErr(w, http.StatusBadRequest, errors.New("namespace, template and replicas are required"))
		return
	}
	in.Namespace = firstNonEmptyStr(in.Namespace, "default")
	in.Name = firstNonEmptyStr(in.Name, in.Template+"-pool")
	if !dnsLabel.MatchString(in.Name) {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("name %q must be a lowercase DNS label", in.Name))
		return
	}
	if in.Replicas < 0 || in.Replicas > maxWarmPoolReplicas {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("replicas must be between 0 and %d", maxWarmPoolReplicas))
		return
	}
	target := fmt.Sprintf("sandboxwarmpools %s/%s", in.Namespace, in.Name)
	if !s.allow(w, r, governance.ActionSandboxCreate, target) {
		return
	}
	if ns := s.policy.Sandboxes.AllowedNamespaces; len(ns) > 0 {
		if d := s.policy.Sandbox(governance.SandboxRequest{Backend: "kubernetes", Namespace: in.Namespace, Network: s.policy.Sandboxes.DefaultNetwork, KernelIsolated: true}); !d.Allowed && d.Rule == "sandboxes.allowedNamespaces" {
			s.recordAudit(r.Context(), "CreateWarmPool", target, d.Err())
			writeErr(w, http.StatusForbidden, d.Err())
			return
		}
	}
	version, ok := s.extensionsVersion(w, r)
	if !ok {
		return
	}
	pool := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": extensionsGroup + "/" + version,
		"kind":       "SandboxWarmPool",
		"metadata": map[string]any{"name": in.Name, "namespace": in.Namespace,
			"labels": map[string]any{labelManagedBy: "kubezilla"}},
		"spec": map[string]any{"replicas": int64(in.Replicas), "sandboxTemplateRef": map[string]any{"name": in.Template}},
	}}
	_, err := ssa(r.Context(), s, extGVR(version, "sandboxwarmpools"), pool, false)
	s.recordAudit(r.Context(), fmt.Sprintf("CreateWarmPool(replicas=%d)", in.Replicas), target, err)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, map[string]any{"namespace": in.Namespace, "name": in.Name, "yaml": toYAML(pool)})
}

// handleStudioClaim takes a ready sandbox from a warm pool.
func (s *Server) handleStudioClaim(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Namespace  string `json:"namespace"`
		WarmPool   string `json:"warmPool"`
		TTLMinutes int    `json:"ttlMinutes"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&in); err != nil || in.WarmPool == "" {
		writeErr(w, http.StatusBadRequest, errors.New("namespace and warmPool are required"))
		return
	}
	in.Namespace = firstNonEmptyStr(in.Namespace, "default")
	if in.TTLMinutes <= 0 {
		in.TTLMinutes = int(s.policy.DefaultTTL().Minutes())
	}
	ttl := time.Duration(in.TTLMinutes) * time.Minute
	name := in.WarmPool + "-" + newID()[:5]
	target := fmt.Sprintf("sandboxclaims %s/%s", in.Namespace, name)
	if !s.allow(w, r, governance.ActionSandboxCreate, target) {
		return
	}
	if ttl > s.policy.MaxTTL() {
		err := &governance.DeniedError{Decision: governance.Decision{Rule: "sandboxes.maxTTL", Reason: fmt.Sprintf("a lifetime of %s is longer than the %s the policy allows", ttl, s.policy.Sandboxes.MaxTTL)}}
		s.recordAudit(r.Context(), "ClaimSandbox", target, err)
		writeErr(w, http.StatusForbidden, err)
		return
	}
	version, ok := s.extensionsVersion(w, r)
	if !ok {
		return
	}
	claim := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": extensionsGroup + "/" + version,
		"kind":       "SandboxClaim",
		"metadata": map[string]any{"name": name, "namespace": in.Namespace,
			"labels": map[string]any{labelManagedBy: "kubezilla"}},
		"spec": map[string]any{
			"warmPoolRef": map[string]any{"name": in.WarmPool},
			"lifecycle": map[string]any{
				"shutdownTime":   time.Now().Add(ttl).UTC().Truncate(time.Second).Format(time.RFC3339),
				"shutdownPolicy": "Delete",
			},
		},
	}}
	start := time.Now()
	_, err := ssa(r.Context(), s, extGVR(version, "sandboxclaims"), claim, false)
	s.recordAudit(r.Context(), fmt.Sprintf("ClaimSandbox(ttl=%dm)", in.TTLMinutes), target, err)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, map[string]any{"namespace": in.Namespace, "name": name, "requestedAt": start})
}

// ---- cost and idle detection ----

// CostRates are hourly prices used to estimate sandbox cost.
type CostRates struct {
	CPUHour    float64 `json:"cpuHour"`
	MemGiBHour float64 `json:"memGiBHour"`
	GPUHour    float64 `json:"gpuHour"`
	Currency   string  `json:"currency"`
}

// DefaultCostRates approximate on-demand cloud prices; override them with
// kz dashboard --cost-cpu-hour, --cost-gib-hour and --cost-gpu-hour.
var DefaultCostRates = CostRates{CPUHour: 0.0316, MemGiBHour: 0.0042, GPUHour: 2.48, Currency: "USD"}

// idleMillicores is the CPU use under which a sandbox counts as idle.
const idleMillicores = 5

// SandboxUsage is one row of the cost view.
type SandboxUsage struct {
	Namespace   string    `json:"namespace"`
	Name        string    `json:"name"`
	Pod         string    `json:"pod,omitempty"`
	Mode        string    `json:"mode,omitempty"`
	Created     time.Time `json:"created"`
	AgeHours    float64   `json:"ageHours"`
	CPURequest  int64     `json:"cpuRequestMilli"`
	MemRequest  int64     `json:"memRequestBytes"`
	GPUs        int64     `json:"gpus"`
	CPUUsage    *int64    `json:"cpuUsageMilli,omitempty"`
	MemUsage    *int64    `json:"memUsageBytes,omitempty"`
	CostPerHour float64   `json:"costPerHour"`
	CostSoFar   float64   `json:"costSoFar"`
	Idle        bool      `json:"idle"`
	Suggestion  string    `json:"suggestion,omitempty"`
}

func (s *Server) costRates() CostRates {
	if s.opts.CostRates != nil {
		return *s.opts.CostRates
	}
	return DefaultCostRates
}

// handleStudioUsage estimates what every sandbox costs and flags idle ones.
func (s *Server) handleStudioUsage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	ns := r.URL.Query().Get("namespace")
	api := discoverAgentAPI(s.kc(ctx).Typed.Discovery())
	out := map[string]any{"rates": s.costRates(), "sandboxes": []SandboxUsage{}, "metrics": false}
	if !api.Installed {
		writeJSON(w, out)
		return
	}
	list, err := s.kc(ctx).Dynamic.Resource(sandboxGVR(api.CoreVersion)).Namespace(ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	pods, _ := s.listPods(ctx, ns)
	byOwner := map[string]*corev1.Pod{}
	for i := range pods {
		p := &pods[i]
		for _, ref := range p.OwnerReferences {
			if ref.Kind == "Sandbox" {
				byOwner[string(ref.UID)] = p
			}
		}
	}
	usage := map[string][2]int64{}
	if pm, err := s.kc(ctx).Dynamic.Resource(podMetricsGVR).Namespace(ns).List(ctx, metav1.ListOptions{}); err == nil {
		out["metrics"] = true
		for _, item := range pm.Items {
			var cpu, mem int64
			containers, _, _ := unstructured.NestedSlice(item.Object, "containers")
			for _, c := range containers {
				m, _ := c.(map[string]any)
				u, _ := m["usage"].(map[string]any)
				if q, err := resource.ParseQuantity(fmt.Sprint(u["cpu"])); err == nil {
					cpu += q.MilliValue()
				}
				if q, err := resource.ParseQuantity(fmt.Sprint(u["memory"])); err == nil {
					mem += q.Value()
				}
			}
			usage[item.GetNamespace()+"/"+item.GetName()] = [2]int64{cpu, mem}
		}
	}
	rates := s.costRates()
	rows := []SandboxUsage{}
	now := time.Now()
	for i := range list.Items {
		u := &list.Items[i]
		row := SandboxUsage{Namespace: u.GetNamespace(), Name: u.GetName(), Created: u.GetCreationTimestamp().Time}
		row.Mode, _, _ = unstructured.NestedString(u.Object, "spec", "operatingMode")
		row.AgeHours = math.Max(now.Sub(row.Created).Hours(), 0)
		var spec *corev1.PodSpec
		if p := byOwner[string(u.GetUID())]; p != nil {
			row.Pod = p.Name
			spec = &p.Spec
			if v, ok := usage[p.Namespace+"/"+p.Name]; ok {
				row.CPUUsage, row.MemUsage = &v[0], &v[1]
			}
		} else {
			spec = templatePodSpec(u)
		}
		if spec != nil {
			for _, c := range spec.Containers {
				row.CPURequest += c.Resources.Requests.Cpu().MilliValue()
				row.MemRequest += c.Resources.Requests.Memory().Value()
				for _, g := range []corev1.ResourceName{"nvidia.com/gpu", "amd.com/gpu"} {
					if q, ok := c.Resources.Limits[g]; ok {
						row.GPUs += q.Value()
					}
				}
			}
		}
		if row.Pod != "" && row.Mode != "Suspended" {
			row.CostPerHour = float64(row.CPURequest)/1000*rates.CPUHour +
				float64(row.MemRequest)/(1<<30)*rates.MemGiBHour + float64(row.GPUs)*rates.GPUHour
		}
		row.CostSoFar = row.CostPerHour * row.AgeHours
		if row.CPUUsage != nil && *row.CPUUsage < idleMillicores && row.Mode != "Suspended" {
			row.Idle = true
			row.Suggestion = "Idle: suspend it to free its CPU and memory; resume brings it back."
		}
		rows = append(rows, row)
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].CostPerHour > rows[j].CostPerHour })
	out["sandboxes"] = rows
	writeJSON(w, out)
}
