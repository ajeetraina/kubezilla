// Package governance decides what KubeZilla, and the people driving it, may
// do: which models may see cluster data, which actions are allowed, and what
// a sandbox may look like. One Policy file governs the dashboard, Fix it and
// every sandbox backend, and every decision names the rule that made it.
package governance

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"path"
	"slices"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/resource"
	"sigs.k8s.io/yaml"
)

// APIVersion and Kind identify a policy file.
const (
	APIVersion = "kubezilla.dev/v1alpha1"
	Kind       = "Policy"
)

// Actions the policy can allow or deny.
const (
	ActionExec          = "exec"
	ActionApply         = "apply"
	ActionDelete        = "delete"
	ActionScale         = "scale"
	ActionFix           = "fix"
	ActionSandboxCreate = "sandbox.create"
)

// Network modes for a sandbox.
const (
	NetworkNone = "none" // no ingress, no egress
	NetworkWeb  = "web"  // DNS + HTTP(S) to the internet, nothing inside the cluster
	NetworkOpen = "open" // no NetworkPolicy
)

// Policy is the governance file (kind: Policy).
type Policy struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Metadata   struct {
		Name string `json:"name,omitempty"`
	} `json:"metadata"`
	Models    ModelRules   `json:"models"`
	Actions   ActionRules  `json:"actions"`
	Sandboxes SandboxRules `json:"sandboxes"`

	// Source is where the policy came from ("built-in" or a file path).
	Source string `json:"source,omitempty"`
}

// ModelRules govern which LLMs may receive cluster data.
type ModelRules struct {
	// AllowedProviders lists provider or preset IDs (anthropic, openai,
	// gemini, ollama, docker-model-runner, ...). Empty allows all.
	AllowedProviders []string `json:"allowedProviders,omitempty"`
	// LocalOnly allows only models served from this machine or the cluster
	// network (loopback or private addresses), so no data leaves it.
	LocalOnly bool `json:"localOnly,omitempty"`
}

// ActionRules govern what can be changed.
type ActionRules struct {
	// Deny lists actions that are refused (exec, apply, delete, scale, fix,
	// sandbox.create).
	Deny []string `json:"deny,omitempty"`
	// AllowedStrategies limits Fix it to these strategies. Empty allows all.
	AllowedStrategies []string `json:"allowedStrategies,omitempty"`
}

// SandboxRules govern sandboxes on every backend.
type SandboxRules struct {
	// AllowedImages are path.Match patterns (e.g. "dhi.io/*",
	// "docker.io/library/*"). Empty allows any image.
	AllowedImages []string `json:"allowedImages,omitempty"`
	// RequireDigest refuses images that are not pinned by @sha256 digest.
	RequireDigest bool `json:"requireDigest,omitempty"`
	// DefaultTTL and MaxTTL bound a sandbox's lifetime ("1h", "30m").
	DefaultTTL string `json:"defaultTTL,omitempty"`
	MaxTTL     string `json:"maxTTL,omitempty"`
	// MaxCPU and MaxMemory cap resource limits ("2", "4Gi").
	MaxCPU    string `json:"maxCPU,omitempty"`
	MaxMemory string `json:"maxMemory,omitempty"`
	// NetworkModes lists allowed modes (none, web, open). Empty allows all.
	NetworkModes []string `json:"networkModes,omitempty"`
	// DefaultNetwork is used when a request does not choose one.
	DefaultNetwork string `json:"defaultNetwork,omitempty"`
	// RequireKernelIsolation refuses to create a sandbox unless it gets its
	// own kernel (gVisor or Kata on Kubernetes; Docker Sandboxes always do).
	RequireKernelIsolation bool `json:"requireKernelIsolation,omitempty"`
	// AllowedNamespaces limits Kubernetes sandboxes to these namespaces.
	AllowedNamespaces []string `json:"allowedNamespaces,omitempty"`
}

// Decision is the outcome of one policy check.
type Decision struct {
	Allowed bool   `json:"allowed"`
	Rule    string `json:"rule,omitempty"`
	Reason  string `json:"reason,omitempty"`
}

// Err returns nil when allowed, otherwise an error naming the rule.
func (d Decision) Err() error {
	if d.Allowed {
		return nil
	}
	return &DeniedError{Decision: d}
}

// DeniedError is returned for an action the policy refuses.
type DeniedError struct{ Decision Decision }

func (e *DeniedError) Error() string {
	return fmt.Sprintf("denied by policy (%s): %s", e.Decision.Rule, e.Decision.Reason)
}

func allow() Decision { return Decision{Allowed: true} }

func deny(rule, format string, a ...any) Decision {
	return Decision{Rule: rule, Reason: fmt.Sprintf(format, a...)}
}

// Default is the built-in policy: every action allowed, sandboxes closed to
// the network by default, an hour to live and modest limits.
func Default() *Policy {
	p := &Policy{APIVersion: APIVersion, Kind: Kind, Source: "built-in"}
	p.Metadata.Name = "default"
	p.Sandboxes = SandboxRules{
		DefaultTTL:     "1h",
		MaxTTL:         "24h",
		MaxCPU:         "4",
		MaxMemory:      "8Gi",
		DefaultNetwork: NetworkNone,
	}
	return p
}

// Load reads a policy file. Fields it leaves out keep the built-in defaults.
func Load(file string) (*Policy, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	return Parse(b, file)
}

// Parse decodes and validates a policy document.
func Parse(b []byte, source string) (*Policy, error) {
	p := Default()
	if err := yaml.UnmarshalStrict(b, p); err != nil {
		return nil, fmt.Errorf("%s: %w", source, err)
	}
	p.Source = source
	if err := p.Validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", source, err)
	}
	return p, nil
}

// Validate checks the policy is well formed.
func (p *Policy) Validate() error {
	if p.APIVersion != APIVersion || p.Kind != Kind {
		return fmt.Errorf("want apiVersion %s and kind %s, got %q/%q", APIVersion, Kind, p.APIVersion, p.Kind)
	}
	known := []string{ActionExec, ActionApply, ActionDelete, ActionScale, ActionFix, ActionSandboxCreate}
	for _, a := range p.Actions.Deny {
		if !slices.Contains(known, a) {
			return fmt.Errorf("actions.deny: unknown action %q (known: %s)", a, strings.Join(known, ", "))
		}
	}
	s := p.Sandboxes
	for _, pat := range s.AllowedImages {
		if _, err := path.Match(pat, ""); err != nil {
			return fmt.Errorf("sandboxes.allowedImages: bad pattern %q", pat)
		}
	}
	def, err := parseTTL("sandboxes.defaultTTL", s.DefaultTTL)
	if err != nil {
		return err
	}
	maxTTL, err := parseTTL("sandboxes.maxTTL", s.MaxTTL)
	if err != nil {
		return err
	}
	if def > maxTTL {
		return fmt.Errorf("sandboxes.defaultTTL %s is longer than maxTTL %s", s.DefaultTTL, s.MaxTTL)
	}
	for field, q := range map[string]string{"sandboxes.maxCPU": s.MaxCPU, "sandboxes.maxMemory": s.MaxMemory} {
		if q == "" {
			return fmt.Errorf("%s is required", field)
		}
		if _, err := resource.ParseQuantity(q); err != nil {
			return fmt.Errorf("%s: %w", field, err)
		}
	}
	modes := []string{NetworkNone, NetworkWeb, NetworkOpen}
	for _, m := range s.NetworkModes {
		if !slices.Contains(modes, m) {
			return fmt.Errorf("sandboxes.networkModes: unknown mode %q", m)
		}
	}
	if !slices.Contains(modes, s.DefaultNetwork) {
		return fmt.Errorf("sandboxes.defaultNetwork: unknown mode %q", s.DefaultNetwork)
	}
	if len(s.NetworkModes) > 0 && !slices.Contains(s.NetworkModes, s.DefaultNetwork) {
		return fmt.Errorf("sandboxes.defaultNetwork %q is not in networkModes", s.DefaultNetwork)
	}
	return nil
}

func parseTTL(field, v string) (time.Duration, error) {
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("%s: want a positive duration like 1h or 30m, got %q", field, v)
	}
	return d, nil
}

// DefaultTTL and MaxTTL return the parsed lifetimes (validated on load).
func (p *Policy) DefaultTTL() time.Duration {
	d, _ := time.ParseDuration(p.Sandboxes.DefaultTTL)
	return d
}

// MaxTTL is the longest lifetime a sandbox may have.
func (p *Policy) MaxTTL() time.Duration {
	d, _ := time.ParseDuration(p.Sandboxes.MaxTTL)
	return d
}

// Action decides whether an action may run at all.
func (p *Policy) Action(action string) Decision {
	if slices.Contains(p.Actions.Deny, action) {
		return deny("actions.deny", "%q is turned off by the policy", action)
	}
	return allow()
}

// Strategy decides whether Fix it may use a remediation strategy.
func (p *Policy) Strategy(name string) Decision {
	if d := p.Action(ActionFix); !d.Allowed {
		return d
	}
	if len(p.Actions.AllowedStrategies) > 0 && !slices.Contains(p.Actions.AllowedStrategies, name) {
		return deny("actions.allowedStrategies", "strategy %q is not in the allowed list", name)
	}
	return allow()
}

// localProviders never send data off the machine or cluster network unless
// pointed elsewhere; their base URL is still checked.
var localProviders = []string{"ollama", "docker-model-runner", "lmstudio", "vllm", "mock"}

// Model decides whether a provider (and its base URL, if any) may be used.
func (p *Policy) Model(provider, baseURL string) Decision {
	if len(p.Models.AllowedProviders) > 0 && !slices.Contains(p.Models.AllowedProviders, provider) {
		return deny("models.allowedProviders", "provider %q is not allowed", provider)
	}
	if !p.Models.LocalOnly || provider == "mock" {
		return allow()
	}
	if baseURL == "" {
		if slices.Contains(localProviders, provider) {
			return allow()
		}
		return deny("models.localOnly", "%q is a hosted model; the policy allows only local models", provider)
	}
	if !localURL(baseURL) {
		return deny("models.localOnly", "%s is not on this machine or a private network", baseURL)
	}
	return allow()
}

func localURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return false
	}
	h := u.Hostname()
	if h == "localhost" || strings.HasSuffix(h, ".localhost") || strings.HasSuffix(h, ".svc") ||
		strings.HasSuffix(h, ".svc.cluster.local") || h == "host.docker.internal" || h == "model-runner.docker.internal" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && (ip.IsLoopback() || ip.IsPrivate())
}

// SandboxRequest is a backend-neutral description of a sandbox to create.
type SandboxRequest struct {
	Backend   string // kubernetes | docker
	Namespace string // Kubernetes only
	Image     string
	CPU       string
	Memory    string
	TTL       time.Duration
	Network   string
	// KernelIsolated reports whether the backend gives the sandbox its own
	// kernel (gVisor/Kata RuntimeClass, or a microVM).
	KernelIsolated bool
}

// Sandbox decides whether a sandbox may be created as requested.
func (p *Policy) Sandbox(r SandboxRequest) Decision {
	if d := p.Action(ActionSandboxCreate); !d.Allowed {
		return d
	}
	s := p.Sandboxes
	if r.Backend == "kubernetes" && len(s.AllowedNamespaces) > 0 && !slices.Contains(s.AllowedNamespaces, r.Namespace) {
		return deny("sandboxes.allowedNamespaces", "namespace %q is not allowed for sandboxes", r.Namespace)
	}
	if r.Image != "" {
		if d := p.Image(r.Image); !d.Allowed {
			return d
		}
	}
	if r.TTL > p.MaxTTL() {
		return deny("sandboxes.maxTTL", "a lifetime of %s is longer than the %s the policy allows", r.TTL, s.MaxTTL)
	}
	if r.CPU != "" && exceeds(r.CPU, s.MaxCPU) {
		return deny("sandboxes.maxCPU", "%s CPU is more than the %s the policy allows", r.CPU, s.MaxCPU)
	}
	if r.Memory != "" && exceeds(r.Memory, s.MaxMemory) {
		return deny("sandboxes.maxMemory", "%s memory is more than the %s the policy allows", r.Memory, s.MaxMemory)
	}
	if len(s.NetworkModes) > 0 && !slices.Contains(s.NetworkModes, r.Network) {
		return deny("sandboxes.networkModes", "network mode %q is not allowed (allowed: %s)", r.Network, strings.Join(s.NetworkModes, ", "))
	}
	if s.RequireKernelIsolation && !r.KernelIsolated {
		return deny("sandboxes.requireKernelIsolation", "the sandbox would share the node's kernel; install a gVisor or Kata RuntimeClass, or use Docker Sandboxes")
	}
	return allow()
}

// Image decides whether an image reference is allowed.
func (p *Policy) Image(image string) Decision {
	s := p.Sandboxes
	if s.RequireDigest && !strings.Contains(image, "@sha256:") {
		return deny("sandboxes.requireDigest", "%s is not pinned by digest", image)
	}
	if len(s.AllowedImages) == 0 {
		return allow()
	}
	ref := NormalizeImage(image)
	for _, pat := range s.AllowedImages {
		if ok, _ := path.Match(pat, ref); ok {
			return allow()
		}
		// "registry/*" also covers deeper paths and tags: registry/a/b:tag.
		if strings.HasSuffix(pat, "/*") && strings.HasPrefix(ref, strings.TrimSuffix(pat, "*")) {
			return allow()
		}
	}
	return deny("sandboxes.allowedImages", "%s is not from an allowed registry (allowed: %s)", ref, strings.Join(s.AllowedImages, ", "))
}

// NormalizeImage expands Docker Hub shorthands: "python:3" becomes
// "docker.io/library/python:3" and "user/app" becomes "docker.io/user/app".
func NormalizeImage(image string) string {
	first, _, hasSlash := strings.Cut(image, "/")
	if !hasSlash {
		return "docker.io/library/" + image
	}
	if !strings.ContainsAny(first, ".:") && first != "localhost" {
		return "docker.io/" + image
	}
	return image
}

func exceeds(v, limit string) bool {
	q, err := resource.ParseQuantity(v)
	if err != nil {
		return true
	}
	l, err := resource.ParseQuantity(limit)
	if err != nil {
		return true
	}
	return q.Cmp(l) > 0
}
