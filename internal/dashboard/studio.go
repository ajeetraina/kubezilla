package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/ajeetraina/kubezilla/internal/governance"

	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/yaml"
)

// Sandbox Studio compiles a short form into a hardened Agent Sandbox: its
// own kernel when the cluster offers gVisor or Kata, non-root, no
// ServiceAccount token, all capabilities dropped, read-only root filesystem,
// bounded resources, a default-deny NetworkPolicy and an expiry. The policy
// decides what the form may ask for.

const (
	labelManagedBy = "app.kubernetes.io/managed-by"
	labelSandbox   = "kubezilla.dev/sandbox"
	labelNetwork   = "kubezilla.dev/network"
	labelTemplate  = "kubezilla.dev/template"
	annoOwner      = "kubezilla.dev/created-by"
	annoMaxUntil   = "kubezilla.dev/max-shutdown-time"
	sandboxUser    = 1000
	containerName  = "sandbox"
)

// installHint tells people how to get Agent Sandbox when it is missing.
const installHint = "Agent Sandbox is not installed in this cluster. Install it with: kubectl apply -f https://github.com/kubernetes-sigs/agent-sandbox/releases/latest/download/sandbox-with-extensions.yaml"

// StudioTemplate is a starting point offered in the form.
type StudioTemplate struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Image       string `json:"image"`
	Description string `json:"description"`
	Shell       string `json:"shell"`
	CPU         string `json:"cpu"`
	Memory      string `json:"memory"`
}

var studioTemplates = []StudioTemplate{
	{"python", "Python", "python:3.13-slim", "Python 3.13 with pip, for notebooks, scripts and agent tools.", "bash", "1", "1Gi"},
	{"node", "Node.js", "node:22-slim", "Node.js 22 LTS with npm, for JavaScript agents and MCP servers.", "bash", "1", "1Gi"},
	{"ubuntu", "Ubuntu", "ubuntu:24.04", "A general-purpose Ubuntu 24.04 shell.", "bash", "500m", "512Mi"},
	{"alpine", "Alpine", "alpine:3.21", "A tiny BusyBox shell that starts in a second.", "sh", "250m", "256Mi"},
	{"custom", "Custom image", "", "Any image the policy allows.", "sh", "500m", "512Mi"},
}

func templateByID(id string) (StudioTemplate, bool) {
	for _, t := range studioTemplates {
		if t.ID == id {
			return t, true
		}
	}
	return StudioTemplate{}, false
}

// isolation describes what kernel a new sandbox would get.
type isolation struct {
	RuntimeClass string `json:"runtimeClass,omitempty"`
	Kind         string `json:"kind"` // gvisor | kata | runc
	Kernel       bool   `json:"kernelIsolated"`
	Message      string `json:"message"`
}

// detectIsolation picks the strongest RuntimeClass the cluster offers.
func (s *Server) detectIsolation(ctx context.Context) isolation {
	rcs, err := s.kc(ctx).Typed.NodeV1().RuntimeClasses().List(ctx, metav1.ListOptions{})
	if err == nil {
		var kata string
		for _, rc := range rcs.Items {
			h := strings.ToLower(rc.Handler + " " + rc.Name)
			switch {
			case strings.Contains(h, "gvisor") || strings.Contains(h, "runsc"):
				return isolation{RuntimeClass: rc.Name, Kind: "gvisor", Kernel: true,
					Message: "Sandboxes run under gVisor (RuntimeClass " + rc.Name + "): a user-space kernel between the agent and the node."}
			case strings.Contains(h, "kata") && kata == "":
				kata = rc.Name
			}
		}
		if kata != "" {
			return isolation{RuntimeClass: kata, Kind: "kata", Kernel: true,
				Message: "Sandboxes run in Kata micro-VMs (RuntimeClass " + kata + "): each gets its own kernel."}
		}
	}
	return isolation{Kind: "runc", Message: "No gVisor or Kata RuntimeClass found, so sandboxes share the node's kernel. Everything else is locked down; add a RuntimeClass for kernel isolation, or use a Docker Sandbox (microVM) on your machine."}
}

func (s *Server) handleStudio(w http.ResponseWriter, r *http.Request) {
	api := discoverAgentAPI(s.kc(r.Context()).Typed.Discovery())
	writeJSON(w, map[string]any{
		"agentAPI":     api,
		"installHint":  installHint,
		"templates":    studioTemplates,
		"isolation":    s.detectIsolation(r.Context()),
		"rules":        s.policy.Sandboxes,
		"defaultTTL":   int(s.policy.DefaultTTL().Minutes()),
		"maxTTL":       int(s.policy.MaxTTL().Minutes()),
		"canCreate":    s.opts.EnableActions && s.policy.Action(governance.ActionSandboxCreate).Allowed,
		"networkModes": networkModes(s.policy),
		"docker":       s.sbx.status(),
	})
}

func networkModes(p *governance.Policy) []string {
	if len(p.Sandboxes.NetworkModes) > 0 {
		return p.Sandboxes.NetworkModes
	}
	return []string{governance.NetworkNone, governance.NetworkWeb, governance.NetworkOpen}
}

// studioRequest is the Sandbox Studio form.
type studioRequest struct {
	Namespace  string            `json:"namespace"`
	Name       string            `json:"name"`
	Template   string            `json:"template"`
	Image      string            `json:"image"`
	CPU        string            `json:"cpu"`
	Memory     string            `json:"memory"`
	TTLMinutes int               `json:"ttlMinutes"`
	Network    string            `json:"network"`
	Env        map[string]string `json:"env,omitempty"`
	DryRun     bool              `json:"dryRun"`
}

var dnsLabel = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)
var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// normalize fills defaults from the template and policy and validates shape.
func (s *Server) normalize(in *studioRequest) error {
	t, ok := templateByID(firstNonEmptyStr(in.Template, "python"))
	if !ok {
		return fmt.Errorf("unknown template %q", in.Template)
	}
	in.Template = t.ID
	if in.Image == "" {
		in.Image = t.Image
	}
	if in.Image == "" {
		return errors.New("pick an image for a custom sandbox")
	}
	if strings.ContainsAny(in.Image, " \t\n") {
		return errors.New("the image reference has spaces in it")
	}
	in.CPU = firstNonEmptyStr(in.CPU, t.CPU)
	in.Memory = firstNonEmptyStr(in.Memory, t.Memory)
	for name, q := range map[string]string{"cpu": in.CPU, "memory": in.Memory} {
		if _, err := resource.ParseQuantity(q); err != nil {
			return fmt.Errorf("%s: %q is not a quantity", name, q)
		}
	}
	if in.TTLMinutes <= 0 {
		in.TTLMinutes = int(s.policy.DefaultTTL().Minutes())
	}
	in.Network = firstNonEmptyStr(in.Network, s.policy.Sandboxes.DefaultNetwork)
	in.Namespace = firstNonEmptyStr(in.Namespace, "default")
	if in.Name == "" {
		in.Name = t.ID + "-" + newID()[:5]
	}
	if !dnsLabel.MatchString(in.Name) || len(in.Name) > 52 {
		return fmt.Errorf("name %q must be a lowercase DNS label of at most 52 characters", in.Name)
	}
	for k := range in.Env {
		if !envName.MatchString(k) {
			return fmt.Errorf("environment variable name %q is not valid", k)
		}
	}
	return nil
}

func (s *Server) decide(in studioRequest, iso isolation) governance.Decision {
	return s.policy.Sandbox(governance.SandboxRequest{
		Backend: "kubernetes", Namespace: in.Namespace, Image: in.Image, CPU: in.CPU, Memory: in.Memory,
		TTL: time.Duration(in.TTLMinutes) * time.Minute, Network: in.Network, KernelIsolated: iso.Kernel,
	})
}

// sandboxPodTemplate is the hardened pod template every Studio sandbox uses.
func sandboxPodTemplate(in studioRequest, iso isolation) map[string]any {
	shell := "sh"
	if t, ok := templateByID(in.Template); ok && t.ID != "custom" {
		shell = t.Shell
	}
	env := []any{
		map[string]any{"name": "HOME", "value": "/workspace"},
		map[string]any{"name": "KUBEZILLA_SANDBOX", "value": in.Name},
		map[string]any{"name": "KUBEZILLA_SHELL", "value": shell},
	}
	for k, v := range in.Env {
		env = append(env, map[string]any{"name": k, "value": v})
	}
	spec := map[string]any{
		"automountServiceAccountToken": false,
		"enableServiceLinks":           false,
		"hostNetwork":                  false,
		"securityContext": map[string]any{
			"runAsNonRoot": true, "runAsUser": int64(sandboxUser), "runAsGroup": int64(sandboxUser), "fsGroup": int64(sandboxUser),
			"seccompProfile": map[string]any{"type": "RuntimeDefault"},
		},
		"containers": []any{map[string]any{
			"name":  containerName,
			"image": in.Image,
			// Stay alive for interactive use and exit promptly on SIGTERM.
			"command":    []any{"/bin/sh", "-c", "trap 'exit 0' TERM INT; while :; do sleep 3600 & wait $!; done"},
			"workingDir": "/workspace",
			"env":        env,
			"resources": map[string]any{
				"requests": map[string]any{"cpu": smaller(in.CPU, "100m"), "memory": smaller(in.Memory, "128Mi")},
				"limits":   map[string]any{"cpu": in.CPU, "memory": in.Memory, "ephemeral-storage": "2Gi"},
			},
			"securityContext": map[string]any{
				"allowPrivilegeEscalation": false,
				"privileged":               false,
				"readOnlyRootFilesystem":   true,
				"capabilities":             map[string]any{"drop": []any{"ALL"}},
			},
			"volumeMounts": []any{
				map[string]any{"name": "workspace", "mountPath": "/workspace"},
				map[string]any{"name": "tmp", "mountPath": "/tmp"},
			},
		}},
		"volumes": []any{
			map[string]any{"name": "workspace", "emptyDir": map[string]any{"sizeLimit": "1Gi"}},
			map[string]any{"name": "tmp", "emptyDir": map[string]any{"sizeLimit": "256Mi"}},
		},
	}
	if iso.RuntimeClass != "" {
		spec["runtimeClassName"] = iso.RuntimeClass
	}
	return map[string]any{
		"metadata": map[string]any{"labels": map[string]any{
			labelManagedBy: "kubezilla", labelSandbox: in.Name, labelNetwork: in.Network, labelTemplate: in.Template,
		}},
		"spec": spec,
	}
}

// smaller returns the smaller of a quantity and a floor (requests never
// exceed limits).
func smaller(q, floor string) string {
	a, err1 := resource.ParseQuantity(q)
	b, err2 := resource.ParseQuantity(floor)
	if err1 != nil || err2 != nil || a.Cmp(b) < 0 {
		return q
	}
	return floor
}

// compileSandbox builds the Sandbox object.
func compileSandbox(version string, in studioRequest, iso isolation, now time.Time, maxTTL time.Duration, actor string) *unstructured.Unstructured {
	shutdown := now.Add(time.Duration(in.TTLMinutes) * time.Minute).UTC().Truncate(time.Second)
	u := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sandboxGroup + "/" + version,
		"kind":       "Sandbox",
		"metadata": map[string]any{
			"name": in.Name, "namespace": in.Namespace,
			"labels": map[string]any{labelManagedBy: "kubezilla", labelSandbox: in.Name, labelNetwork: in.Network, labelTemplate: in.Template},
			"annotations": map[string]any{
				annoOwner:    firstNonEmptyStr(actor, "kz dashboard"),
				annoMaxUntil: now.Add(maxTTL).UTC().Truncate(time.Second).Format(time.RFC3339),
			},
		},
		"spec": map[string]any{
			"podTemplate":    sandboxPodTemplate(in, iso),
			"shutdownTime":   shutdown.Format(time.RFC3339),
			"shutdownPolicy": "Delete",
		},
	}}
	return u
}

// networkPolicyRules returns ingress/egress for a mode (nil, false for open).
func networkPolicyRules(mode string) (ingress, egress []any, ok bool) {
	switch mode {
	case governance.NetworkNone:
		return []any{}, []any{}, true
	case governance.NetworkWeb:
		dns := map[string]any{
			"to": []any{map[string]any{
				"namespaceSelector": map[string]any{"matchLabels": map[string]any{"kubernetes.io/metadata.name": "kube-system"}},
				"podSelector":       map[string]any{"matchLabels": map[string]any{"k8s-app": "kube-dns"}},
			}},
			"ports": []any{map[string]any{"protocol": "UDP", "port": int64(53)}, map[string]any{"protocol": "TCP", "port": int64(53)}},
		}
		web := map[string]any{
			"to": []any{map[string]any{"ipBlock": map[string]any{
				"cidr":   "0.0.0.0/0",
				"except": []any{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "169.254.0.0/16", "100.64.0.0/10"},
			}}},
			"ports": []any{map[string]any{"protocol": "TCP", "port": int64(80)}, map[string]any{"protocol": "TCP", "port": int64(443)}},
		}
		return []any{}, []any{dns, web}, true
	}
	return nil, nil, false
}

// compileNetworkPolicy fences a sandbox: none blocks all traffic; web allows
// DNS and HTTP(S) to the internet but nothing inside the cluster, the node
// network or cloud metadata endpoints.
func compileNetworkPolicy(in studioRequest) *unstructured.Unstructured {
	ingress, egress, ok := networkPolicyRules(in.Network)
	if !ok {
		return nil
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "networking.k8s.io/v1",
		"kind":       "NetworkPolicy",
		"metadata": map[string]any{
			"name": "kz-sandbox-" + in.Name, "namespace": in.Namespace,
			"labels": map[string]any{labelManagedBy: "kubezilla", labelSandbox: in.Name},
		},
		"spec": map[string]any{
			"podSelector": map[string]any{"matchLabels": map[string]any{labelSandbox: in.Name}},
			"policyTypes": []any{"Ingress", "Egress"},
			"ingress":     ingress,
			"egress":      egress,
		},
	}}
}

var netpolGVR = schema.GroupVersionResource{Group: "networking.k8s.io", Version: "v1", Resource: "networkpolicies"}

func sandboxGVR(version string) schema.GroupVersionResource {
	return schema.GroupVersionResource{Group: sandboxGroup, Version: version, Resource: "sandboxes"}
}

func extGVR(version, resource string) schema.GroupVersionResource {
	return schema.GroupVersionResource{Group: extensionsGroup, Version: version, Resource: resource}
}

func toYAML(objs ...*unstructured.Unstructured) string {
	var docs []string
	for _, o := range objs {
		if o == nil {
			continue
		}
		b, _ := yaml.Marshal(o.Object)
		docs = append(docs, string(b))
	}
	return strings.Join(docs, "---\n")
}

func ssa(ctx context.Context, s *Server, gvr schema.GroupVersionResource, u *unstructured.Unstructured, dryRun bool) (*unstructured.Unstructured, error) {
	b, err := json.Marshal(u.Object)
	if err != nil {
		return nil, err
	}
	opts := metav1.PatchOptions{FieldManager: "kubezilla-studio", Force: &forceApply}
	if dryRun {
		opts.DryRun = []string{metav1.DryRunAll}
	}
	return s.kc(ctx).Dynamic.Resource(gvr).Namespace(u.GetNamespace()).Patch(ctx, u.GetName(), types.ApplyPatchType, b, opts)
}

// handleStudioCreate previews (dryRun) or creates a governed sandbox.
func (s *Server) handleStudioCreate(w http.ResponseWriter, r *http.Request) {
	var in studioRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if err := s.normalize(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	ctx := r.Context()
	api := discoverAgentAPI(s.kc(ctx).Typed.Discovery())
	iso := s.detectIsolation(ctx)
	version := firstNonEmptyStr(api.CoreVersion, "v1beta1")
	sb := compileSandbox(version, in, iso, time.Now(), s.policy.MaxTTL(), s.opts.Actor)
	np := compileNetworkPolicy(in)
	decision := s.decide(in, iso)
	target := fmt.Sprintf("sandboxes %s/%s", in.Namespace, in.Name)

	resp := map[string]any{"namespace": in.Namespace, "name": in.Name, "yaml": toYAML(sb, np),
		"decision": decision, "isolation": iso, "request": in}
	if in.DryRun {
		writeJSON(w, resp)
		return
	}
	if !s.allow(w, r, governance.ActionSandboxCreate, target) {
		return
	}
	if !decision.Allowed {
		s.recordAudit(r.Context(), "CreateSandbox", target, decision.Err())
		writeErr(w, http.StatusForbidden, decision.Err())
		return
	}
	if !api.Installed {
		writeErr(w, http.StatusFailedDependency, errors.New(installHint))
		return
	}
	created, err := ssa(ctx, s, sandboxGVR(version), sb, false)
	if err == nil && np != nil {
		// The NetworkPolicy belongs to the Sandbox, so it goes when the
		// sandbox expires. It is applied before the pod can do anything
		// useful: the controller schedules the pod after this call returns.
		np.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: created.GetAPIVersion(), Kind: "Sandbox",
			Name: created.GetName(), UID: created.GetUID()}})
		if _, err = ssa(ctx, s, netpolGVR, np, false); err != nil {
			// A sandbox without its fence must not stay up.
			_ = s.kc(ctx).Dynamic.Resource(sandboxGVR(version)).Namespace(in.Namespace).Delete(context.WithoutCancel(ctx), in.Name, metav1.DeleteOptions{})
			err = fmt.Errorf("could not apply the sandbox NetworkPolicy, so the sandbox was removed: %w", err)
		}
	}
	s.recordAudit(r.Context(), fmt.Sprintf("CreateSandbox(%s,%s,net=%s,ttl=%dm)", in.Template, iso.Kind, in.Network, in.TTLMinutes), target, err)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, resp)
}

// handleStudioOp suspends, resumes, extends or deletes a sandbox.
func (s *Server) handleStudioOp(w http.ResponseWriter, r *http.Request) {
	ns, name, op := r.PathValue("namespace"), r.PathValue("name"), r.PathValue("op")
	target := fmt.Sprintf("sandboxes %s/%s", ns, name)
	action := governance.ActionScale
	if op == "delete" {
		action = governance.ActionDelete
	}
	if !s.allow(w, r, action, target) {
		return
	}
	ctx := r.Context()
	api := discoverAgentAPI(s.kc(ctx).Typed.Discovery())
	if !api.Installed {
		writeErr(w, http.StatusFailedDependency, errors.New(installHint))
		return
	}
	res := s.kc(ctx).Dynamic.Resource(sandboxGVR(api.CoreVersion)).Namespace(ns)
	var patch map[string]any
	switch op {
	case "suspend":
		patch = map[string]any{"spec": map[string]any{"operatingMode": "Suspended"}}
	case "resume":
		patch = map[string]any{"spec": map[string]any{"operatingMode": "Running"}}
	case "extend":
		mins, _ := strconv.Atoi(r.URL.Query().Get("minutes"))
		if mins <= 0 {
			mins = 30
		}
		cur, err := res.Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			writeErr(w, http.StatusBadGateway, err)
			return
		}
		next, err := extendShutdown(cur, time.Duration(mins)*time.Minute, s.policy.MaxTTL(), time.Now())
		if err != nil {
			s.recordAudit(r.Context(), "ExtendSandbox", target, err)
			writeErr(w, http.StatusForbidden, err)
			return
		}
		patch = map[string]any{"spec": map[string]any{"shutdownTime": next.Format(time.RFC3339)}}
	case "delete":
		err := res.Delete(ctx, name, metav1.DeleteOptions{})
		s.recordAudit(r.Context(), "DeleteSandbox", target, err)
		if err != nil {
			writeErr(w, http.StatusBadGateway, err)
			return
		}
		writeJSON(w, map[string]string{"result": "deleted"})
		return
	default:
		writeErr(w, http.StatusBadRequest, fmt.Errorf("unknown operation %q", op))
		return
	}
	b, _ := json.Marshal(patch)
	_, err := res.Patch(ctx, name, types.MergePatchType, b, metav1.PatchOptions{FieldManager: "kubezilla-studio"})
	s.recordAudit(r.Context(), strings.ToUpper(op[:1])+op[1:]+"Sandbox", target, err)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, map[string]string{"result": op})
}

// extendShutdown moves a sandbox's expiry later, never past the policy's
// maximum lifetime counted from creation.
func extendShutdown(u *unstructured.Unstructured, by, maxTTL time.Duration, now time.Time) (time.Time, error) {
	base := now
	if v, _, _ := unstructured.NestedString(u.Object, "spec", "shutdownTime"); v != "" {
		if t, err := time.Parse(time.RFC3339, v); err == nil && t.After(now) {
			base = t
		}
	}
	limit := u.GetCreationTimestamp().Add(maxTTL)
	if v := u.GetAnnotations()[annoMaxUntil]; v != "" {
		if t, err := time.Parse(time.RFC3339, v); err == nil && t.Before(limit) {
			limit = t
		}
	}
	next := base.Add(by).UTC().Truncate(time.Second)
	if next.After(limit) {
		if !limit.After(base) {
			return time.Time{}, &governance.DeniedError{Decision: governance.Decision{Rule: "sandboxes.maxTTL",
				Reason: "the sandbox has reached the longest lifetime the policy allows"}}
		}
		next = limit.UTC().Truncate(time.Second)
	}
	return next, nil
}
