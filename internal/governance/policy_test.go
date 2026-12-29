package governance

import (
	"errors"
	"strings"
	"testing"
	"time"
)

const strict = `
apiVersion: kubezilla.dev/v1alpha1
kind: Policy
metadata: {name: strict}
models:
  localOnly: true
actions:
  deny: [delete]
  allowedStrategies: [probe-port-mismatch]
sandboxes:
  allowedImages: ["dhi.io/*", "docker.io/library/python:*"]
  maxTTL: 2h
  defaultTTL: 30m
  maxCPU: "1"
  maxMemory: 1Gi
  networkModes: [none, web]
  requireKernelIsolation: true
  allowedNamespaces: [sandboxes]
`

func mustParse(t *testing.T, s string) *Policy {
	t.Helper()
	p, err := Parse([]byte(s), "test.yaml")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestDefaultIsValidAndPermissive(t *testing.T) {
	p := Default()
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, a := range []string{ActionExec, ActionApply, ActionDelete, ActionFix, ActionSandboxCreate} {
		if !p.Action(a).Allowed {
			t.Errorf("default policy denies %s", a)
		}
	}
	if !p.Model("anthropic", "").Allowed {
		t.Error("default policy denies hosted models")
	}
	d := p.Sandbox(SandboxRequest{Backend: "kubernetes", Namespace: "x", Image: "alpine:3", CPU: "1", Memory: "1Gi", TTL: time.Hour, Network: NetworkNone})
	if !d.Allowed {
		t.Errorf("default policy denies a modest sandbox: %+v", d)
	}
	if p.DefaultTTL() != time.Hour || p.Sandboxes.DefaultNetwork != NetworkNone {
		t.Errorf("defaults: ttl=%s network=%s", p.DefaultTTL(), p.Sandboxes.DefaultNetwork)
	}
}

func TestParseKeepsDefaultsForOmittedFields(t *testing.T) {
	p := mustParse(t, "apiVersion: kubezilla.dev/v1alpha1\nkind: Policy\nactions:\n  deny: [exec]\n")
	if p.MaxTTL() != 24*time.Hour || p.Sandboxes.MaxMemory != "8Gi" {
		t.Errorf("omitted fields lost their defaults: %+v", p.Sandboxes)
	}
	if p.Action(ActionExec).Allowed {
		t.Error("exec should be denied")
	}
}

func TestParseRejectsBadPolicies(t *testing.T) {
	head := "apiVersion: kubezilla.dev/v1alpha1\nkind: Policy\n"
	for name, doc := range map[string]string{
		"wrong kind":     "apiVersion: kubezilla.dev/v1alpha1\nkind: Nope\n",
		"unknown field":  head + "bogus: 1\n",
		"unknown action": head + "actions: {deny: [launch]}\n",
		"bad ttl":        head + "sandboxes: {maxTTL: soon}\n",
		"default > max":  head + "sandboxes: {maxTTL: 1h, defaultTTL: 2h}\n",
		"bad quantity":   head + "sandboxes: {maxCPU: lots}\n",
		"bad network":    head + "sandboxes: {networkModes: [wide]}\n",
		"default not in": head + "sandboxes: {networkModes: [web]}\n",
		"bad glob":       head + "sandboxes: {allowedImages: ['[']}\n",
	} {
		if _, err := Parse([]byte(doc), name); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestStrictPolicy(t *testing.T) {
	p := mustParse(t, strict)
	ok := SandboxRequest{Backend: "kubernetes", Namespace: "sandboxes", Image: "python:3.13-slim", CPU: "500m", Memory: "512Mi", TTL: time.Hour, Network: NetworkWeb, KernelIsolated: true}
	if d := p.Sandbox(ok); !d.Allowed {
		t.Fatalf("expected allowed, got %+v", d)
	}
	cases := map[string]struct {
		mut  func(*SandboxRequest)
		rule string
	}{
		"namespace": {func(r *SandboxRequest) { r.Namespace = "default" }, "sandboxes.allowedNamespaces"},
		"image":     {func(r *SandboxRequest) { r.Image = "node:22" }, "sandboxes.allowedImages"},
		"ttl":       {func(r *SandboxRequest) { r.TTL = 3 * time.Hour }, "sandboxes.maxTTL"},
		"cpu":       {func(r *SandboxRequest) { r.CPU = "2" }, "sandboxes.maxCPU"},
		"memory":    {func(r *SandboxRequest) { r.Memory = "2Gi" }, "sandboxes.maxMemory"},
		"network":   {func(r *SandboxRequest) { r.Network = NetworkOpen }, "sandboxes.networkModes"},
		"kernel":    {func(r *SandboxRequest) { r.KernelIsolated = false }, "sandboxes.requireKernelIsolation"},
	}
	for name, c := range cases {
		r := ok
		c.mut(&r)
		d := p.Sandbox(r)
		if d.Allowed || d.Rule != c.rule {
			t.Errorf("%s: got %+v, want rule %s", name, d, c.rule)
		}
	}
	// Docker sandboxes are not namespaced.
	docker := ok
	docker.Backend, docker.Namespace, docker.Image = "docker", "", "dhi.io/python:3"
	if d := p.Sandbox(docker); !d.Allowed {
		t.Errorf("docker backend: %+v", d)
	}
	if p.Action(ActionDelete).Allowed {
		t.Error("delete should be denied")
	}
	if !p.Strategy("probe-port-mismatch").Allowed || p.Strategy("oomkilled-memory-bump").Allowed {
		t.Error("strategy allow-list not applied")
	}
}

func TestModelLocalOnly(t *testing.T) {
	p := mustParse(t, strict)
	for _, c := range []struct {
		provider, url string
		want          bool
	}{
		{"anthropic", "", false},
		{"openai", "https://api.openai.com/v1", false},
		{"openai", "http://localhost:12434/engines/v1", true},
		{"openai", "http://10.0.0.5:8000/v1", true},
		{"openai", "http://vllm.models.svc.cluster.local/v1", true},
		{"ollama", "", true},
		{"ollama", "https://ollama.example.com", false},
		{"mock", "", true},
	} {
		if got := p.Model(c.provider, c.url).Allowed; got != c.want {
			t.Errorf("Model(%s, %s) = %v, want %v", c.provider, c.url, got, c.want)
		}
	}
	p.Models.AllowedProviders = []string{"ollama"}
	if p.Model("docker-model-runner", "").Allowed {
		t.Error("allowedProviders not applied")
	}
}

func TestImageRules(t *testing.T) {
	p := Default()
	p.Sandboxes.AllowedImages = []string{"dhi.io/*", "docker.io/library/*"}
	for img, want := range map[string]bool{
		"alpine":                  true,
		"python:3.13-slim":        true,
		"dhi.io/python:3.13":      true,
		"dhi.io/team/python:3.13": true,
		"ghcr.io/x/y:1":           false,
		"user/app:1":              false,
	} {
		if got := p.Image(img).Allowed; got != want {
			t.Errorf("Image(%s) = %v, want %v", img, got, want)
		}
	}
	p.Sandboxes.RequireDigest = true
	if p.Image("alpine:3").Allowed || !p.Image("alpine@sha256:abc").Allowed {
		t.Error("requireDigest not applied")
	}
}

func TestDecisionErr(t *testing.T) {
	err := deny("actions.deny", "nope").Err()
	var de *DeniedError
	if !errors.As(err, &de) || !strings.Contains(err.Error(), "actions.deny") {
		t.Fatalf("got %v", err)
	}
	if allow().Err() != nil {
		t.Fatal("allowed decision returned an error")
	}
}
