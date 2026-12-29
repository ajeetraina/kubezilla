package aibom

import (
	"crypto/rand"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ajeetraina/kubezilla/internal/version"
)

// CycloneDX 1.6 (https://cyclonedx.org/docs/1.6/json/) — only the fields the
// AI-BOM uses.

// BOM is a CycloneDX 1.6 document.
type BOM struct {
	Schema       string       `json:"$schema"`
	BOMFormat    string       `json:"bomFormat"`
	SpecVersion  string       `json:"specVersion"`
	SerialNumber string       `json:"serialNumber"`
	Version      int          `json:"version"`
	Metadata     Metadata     `json:"metadata"`
	Components   []Component  `json:"components"`
	Services     []Service    `json:"services,omitempty"`
	Dependencies []Dependency `json:"dependencies,omitempty"`
}

// Metadata describes the BOM itself.
type Metadata struct {
	Timestamp  string     `json:"timestamp"`
	Tools      Tools      `json:"tools"`
	Component  *Component `json:"component,omitempty"`
	Properties []Property `json:"properties,omitempty"`
}

// Tools lists the tools that produced the BOM.
type Tools struct {
	Components []Component `json:"components"`
}

// Component is a CycloneDX component.
type Component struct {
	BOMRef      string      `json:"bom-ref,omitempty"`
	Type        string      `json:"type"`
	Group       string      `json:"group,omitempty"`
	Name        string      `json:"name"`
	Version     string      `json:"version,omitempty"`
	Description string      `json:"description,omitempty"`
	Purl        string      `json:"purl,omitempty"`
	Hashes      []Hash      `json:"hashes,omitempty"`
	Properties  []Property  `json:"properties,omitempty"`
	Components  []Component `json:"components,omitempty"`
}

// Hash is a content hash.
type Hash struct {
	Alg     string `json:"alg"`
	Content string `json:"content"`
}

// Property is a name/value pair.
type Property struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// Service is an external service, here a hosted LLM API.
type Service struct {
	BOMRef        string            `json:"bom-ref"`
	Provider      *OrganizationalEn `json:"provider,omitempty"`
	Name          string            `json:"name"`
	Description   string            `json:"description,omitempty"`
	Endpoints     []string          `json:"endpoints,omitempty"`
	Authenticated bool              `json:"authenticated"`
	TrustBoundary bool              `json:"x-trust-boundary"`
}

// OrganizationalEn is a CycloneDX organizationalEntity (name only).
type OrganizationalEn struct {
	Name string `json:"name"`
}

// Dependency records that ref depends on other bom-refs.
type Dependency struct {
	Ref       string   `json:"ref"`
	DependsOn []string `json:"dependsOn,omitempty"`
}

var providerEndpoints = map[string]string{
	"OpenAI":           "https://api.openai.com",
	"Azure OpenAI":     "https://openai.azure.com",
	"Anthropic":        "https://api.anthropic.com",
	"Google Gemini":    "https://generativelanguage.googleapis.com",
	"Google Vertex AI": "https://aiplatform.googleapis.com",
	"Hugging Face":     "https://huggingface.co",
	"Mistral AI":       "https://api.mistral.ai",
	"Cohere":           "https://api.cohere.com",
	"Groq":             "https://api.groq.com",
	"Together AI":      "https://api.together.xyz",
	"DeepSeek":         "https://api.deepseek.com",
	"xAI":              "https://api.x.ai",
	"OpenRouter":       "https://openrouter.ai",
	"AWS Bedrock":      "https://bedrock-runtime.amazonaws.com",
}

const propPrefix = "kubezilla:"

// CycloneDX converts the inventory to a CycloneDX 1.6 BOM. Model servers are
// "machine-learning-model" components; agents, MCP servers, LLM clients and
// GPU workloads are "application" components. Hosted LLM APIs are services,
// linked to the workloads that call them through dependencies.
func (inv Inventory) CycloneDX() BOM {
	ts := inv.GeneratedAt
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	bom := BOM{
		Schema:       "http://cyclonedx.org/schema/bom-1.6.schema.json",
		BOMFormat:    "CycloneDX",
		SpecVersion:  "1.6",
		SerialNumber: "urn:uuid:" + newUUID(),
		Version:      1,
		Metadata: Metadata{
			Timestamp: ts.Format(time.RFC3339),
			Tools: Tools{Components: []Component{{
				Type: "application", Group: "io.kubezilla", Name: "kz", Version: version.Version,
				Description: "KubeZilla AI-BOM scanner",
			}}},
		},
		Components: []Component{},
	}
	cluster := inv.Cluster
	if cluster == "" {
		cluster = "kubernetes"
	}
	bom.Metadata.Component = &Component{BOMRef: "kz:cluster", Type: "platform", Name: cluster, Description: "Kubernetes cluster"}
	scope := inv.Namespace
	if scope == "" {
		scope = "all namespaces"
	}
	bom.Metadata.Properties = []Property{{propPrefix + "scope", scope}}

	providers := map[string]bool{}
	clusterDeps := Dependency{Ref: "kz:cluster"}
	seen := map[string]int{}
	for _, it := range inv.Items {
		ref := fmt.Sprintf("kz:%s:%s/%s/%s", it.Category, it.Namespace, strings.ToLower(it.Kind), it.Name)
		if n := seen[ref]; n > 0 {
			ref += "#" + strconv.Itoa(n)
		}
		seen[ref]++
		bom.Components = append(bom.Components, component(it, ref))
		clusterDeps.DependsOn = append(clusterDeps.DependsOn, ref)
		if len(it.Providers) > 0 {
			dep := Dependency{Ref: ref}
			for _, p := range it.Providers {
				providers[p] = true
				dep.DependsOn = append(dep.DependsOn, serviceRef(p))
			}
			bom.Dependencies = append(bom.Dependencies, dep)
		}
	}
	if len(clusterDeps.DependsOn) > 0 {
		bom.Dependencies = append([]Dependency{clusterDeps}, bom.Dependencies...)
	}

	names := make([]string, 0, len(providers))
	for p := range providers {
		names = append(names, p)
	}
	sort.Strings(names)
	for _, p := range names {
		s := Service{
			BOMRef: serviceRef(p), Provider: &OrganizationalEn{Name: p}, Name: p + " API",
			Description: "Hosted LLM API called from the cluster", Authenticated: true, TrustBoundary: true,
		}
		if ep := providerEndpoints[p]; ep != "" {
			s.Endpoints = []string{ep}
		}
		bom.Services = append(bom.Services, s)
	}
	return bom
}

func serviceRef(provider string) string {
	return "kz:service:" + strings.ToLower(strings.NewReplacer(" ", "-", ".", "-").Replace(provider))
}

func component(it Item, ref string) Component {
	c := Component{BOMRef: ref, Type: "application", Group: it.Namespace, Name: it.Name}
	if it.Category == CategoryModelServer {
		c.Type = "machine-learning-model"
	}
	desc := it.Category.Title()
	if it.Framework != "" {
		desc = it.Framework + " — " + desc
	}
	c.Description = desc

	add := func(k, v string) {
		if v != "" {
			c.Properties = append(c.Properties, Property{propPrefix + k, v})
		}
	}
	add("category", string(it.Category))
	add("kind", it.Kind)
	add("namespace", it.Namespace)
	add("owner", it.Owner)
	add("framework", it.Framework)
	add("model", it.Model)
	if it.Replicas > 0 {
		add("replicas", strconv.Itoa(it.Replicas))
	}
	if it.GPUs > 0 {
		add("gpus", strconv.FormatInt(it.GPUs, 10))
	}
	add("isolation", it.Isolation)
	for _, p := range it.Providers {
		add("llm-provider", p)
	}
	for _, e := range it.Evidence {
		add("evidence", e)
	}

	for i, im := range it.Images {
		c.Components = append(c.Components, imageComponent(im, fmt.Sprintf("%s#image-%d", ref, i)))
	}
	return c
}

// imageComponent describes a container image, pinned by digest when known.
func imageComponent(im Image, ref string) Component {
	repo, tag := splitImage(im.Ref)
	c := Component{BOMRef: ref, Type: "container", Name: repo, Version: tag}
	if hex, ok := strings.CutPrefix(im.Digest, "sha256:"); ok && len(hex) == 64 {
		c.Hashes = []Hash{{Alg: "SHA-256", Content: hex}}
		last := repo[strings.LastIndex(repo, "/")+1:]
		c.Purl = fmt.Sprintf("pkg:oci/%s@sha256%%3A%s?repository_url=%s", last, hex, repo)
		if tag != "" {
			c.Purl += "&tag=" + tag
		}
	}
	return c
}

func splitImage(ref string) (repo, tag string) {
	repo = ref
	if i := strings.Index(repo, "@"); i >= 0 {
		repo = repo[:i]
	}
	if i := strings.LastIndex(repo, ":"); i > strings.LastIndex(repo, "/") {
		return repo[:i], repo[i+1:]
	}
	return repo, ""
}

func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
