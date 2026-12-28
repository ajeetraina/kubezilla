package aibom

import (
	"fmt"
	"net/url"
	"path"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
)

// detection is everything one pod was recognised by.
type detection struct {
	framework string // model-server framework, when it is one
	mcp       bool
	model     string
	gpus      int64
	providers []string
	evidence  []string
}

func (d detection) category() (Category, bool) {
	switch {
	case d.framework != "":
		return CategoryModelServer, true
	case d.mcp:
		return CategoryMCPServer, true
	case len(d.providers) > 0:
		return CategoryLLMClient, true
	case d.gpus > 0:
		return CategoryGPU, true
	}
	return "", false
}

// serverRule recognises a model server by image repository substring or by a
// token in a container name, workload label or entrypoint.
type serverRule struct {
	framework string
	images    []string
	tokens    []string
}

var serverRules = []serverRule{
	{"vLLM", []string{"vllm"}, []string{"vllm"}},
	{"Ollama", []string{"ollama/ollama", "ollama"}, []string{"ollama"}},
	{"Text Generation Inference", []string{"text-generation-inference"}, []string{"text-generation-inference", "text-generation-launcher", "tgi"}},
	{"Text Embeddings Inference", []string{"text-embeddings-inference"}, []string{"text-embeddings-router"}},
	{"llama.cpp server", []string{"llama.cpp", "llama-cpp", "llamacpp"}, []string{"llama-server", "llama.cpp", "llama-cpp", "llamacpp"}},
	{"Triton Inference Server", []string{"tritonserver"}, []string{"tritonserver", "triton"}},
	{"NVIDIA NIM", []string{"nvcr.io/nim/"}, nil},
	{"SGLang", []string{"sglang"}, []string{"sglang"}},
	{"LocalAI", []string{"localai"}, []string{"localai", "local-ai"}},
	{"Ray Serve LLM", []string{"ray-llm"}, nil},
	{"KServe model server", []string{"kserve/huggingfaceserver", "kserve/sklearnserver", "kserve/xgbserver", "kserve/lgbserver", "kserve/pmmlserver", "kserve/paddleserver"}, nil},
	{"TorchServe", []string{"torchserve"}, []string{"torchserve"}},
	{"TensorFlow Serving", []string{"tensorflow/serving"}, []string{"tensorflow_model_server"}},
	{"MLServer", []string{"seldonio/mlserver"}, []string{"mlserver"}},
}

// nameLabels are the labels whose values name what a workload is.
var nameLabels = []string{"app", "app.kubernetes.io/name", "app.kubernetes.io/component", "app.kubernetes.io/part-of", "component"}

// keyRule maps an env var name (exact, or prefix when it ends in "*") to a
// hosted LLM provider.
var keyRules = []struct{ name, provider string }{
	{"OPENAI_API_KEY", "OpenAI"},
	{"OPENAI_ORG_ID", "OpenAI"},
	{"ANTHROPIC_API_KEY", "Anthropic"},
	{"ANTHROPIC_AUTH_TOKEN", "Anthropic"},
	{"GEMINI_API_KEY", "Google Gemini"},
	{"GOOGLE_API_KEY", "Google Gemini"},
	{"GOOGLE_GENAI_API_KEY", "Google Gemini"},
	{"HF_TOKEN", "Hugging Face"},
	{"HF_API_TOKEN", "Hugging Face"},
	{"HUGGING_FACE_HUB_TOKEN", "Hugging Face"},
	{"HUGGINGFACEHUB_API_TOKEN", "Hugging Face"},
	{"AZURE_OPENAI_*", "Azure OpenAI"},
	{"MISTRAL_API_KEY", "Mistral AI"},
	{"COHERE_API_KEY", "Cohere"},
	{"CO_API_KEY", "Cohere"},
	{"GROQ_API_KEY", "Groq"},
	{"TOGETHER_API_KEY", "Together AI"},
	{"DEEPSEEK_API_KEY", "DeepSeek"},
	{"XAI_API_KEY", "xAI"},
	{"OPENROUTER_API_KEY", "OpenRouter"},
}

// hostRules map known hosted-LLM API hosts (exact, or suffix when they start
// with ".") to a provider.
var hostRules = []struct{ host, provider string }{
	{"api.openai.com", "OpenAI"},
	{".openai.azure.com", "Azure OpenAI"},
	{"api.anthropic.com", "Anthropic"},
	{"generativelanguage.googleapis.com", "Google Gemini"},
	{"aiplatform.googleapis.com", "Google Vertex AI"},
	{"-aiplatform.googleapis.com", "Google Vertex AI"},
	{"api-inference.huggingface.co", "Hugging Face"},
	{"router.huggingface.co", "Hugging Face"},
	{".endpoints.huggingface.cloud", "Hugging Face"},
	{"api.mistral.ai", "Mistral AI"},
	{"api.cohere.ai", "Cohere"},
	{"api.cohere.com", "Cohere"},
	{"api.groq.com", "Groq"},
	{"api.together.xyz", "Together AI"},
	{"api.deepseek.com", "DeepSeek"},
	{"api.x.ai", "xAI"},
	{"openrouter.ai", "OpenRouter"},
	{".amazonaws.com", "AWS Bedrock"}, // only when the host also names bedrock; see providerForHost
}

// secretHints map words in a Secret / ConfigMap name to a provider.
var secretHints = []struct{ word, provider string }{
	{"openai", "OpenAI"},
	{"anthropic", "Anthropic"},
	{"claude", "Anthropic"},
	{"gemini", "Google Gemini"},
	{"huggingface", "Hugging Face"},
	{"hf-token", "Hugging Face"},
	{"mistral", "Mistral AI"},
	{"cohere", "Cohere"},
	{"groq", "Groq"},
	{"deepseek", "DeepSeek"},
	{"openrouter", "OpenRouter"},
}

// detectPod inspects one pod. It reads env var names and the names of the
// Secrets and ConfigMaps they come from; it never reads a secret value.
func detectPod(p *corev1.Pod) detection {
	var d detection
	containers := append(append([]corev1.Container{}, p.Spec.InitContainers...), p.Spec.Containers...)

	// Model servers: image first, then names / entrypoints.
	for _, c := range containers {
		repo := imageRepo(c.Image)
		for _, r := range serverRules {
			for _, frag := range r.images {
				if strings.Contains(repo, frag) {
					d.setServer(r.framework, fmt.Sprintf("image %s matches %s", c.Image, r.framework))
				}
			}
		}
		if strings.Contains(repo, "nvcr.io/nim/") && d.model == "" {
			d.model = strings.TrimPrefix(repo[strings.Index(repo, "nvcr.io/nim/"):], "nvcr.io/nim/")
		}
	}
	if d.framework == "" {
		for _, c := range containers {
			for _, r := range serverRules {
				for _, t := range r.tokens {
					switch {
					case bounded(strings.ToLower(c.Name), t):
						d.setServer(r.framework, fmt.Sprintf("container name %q matches %s", c.Name, r.framework))
					case anyBounded(entrypoint(c), t):
						d.setServer(r.framework, fmt.Sprintf("entrypoint %q matches %s", strings.Join(entrypoint(c), " "), r.framework))
					}
				}
			}
		}
	}
	if d.framework == "" {
		for _, k := range nameLabels {
			v := strings.ToLower(p.Labels[k])
			if v == "" {
				continue
			}
			for _, r := range serverRules {
				for _, t := range r.tokens {
					if bounded(v, t) {
						d.setServer(r.framework, fmt.Sprintf("label %s=%s matches %s", k, p.Labels[k], r.framework))
					}
				}
			}
		}
	}
	if d.framework != "" {
		for _, c := range containers {
			if m := modelFromArgs(append(append([]string{}, c.Command...), c.Args...)); m != "" {
				d.model = m
				break
			}
		}
	}

	// MCP servers.
	for _, c := range containers {
		if isMCP(imageRepo(c.Image)) {
			d.addMCP(fmt.Sprintf("image %s looks like an MCP server", c.Image))
		}
		if isMCP(strings.ToLower(c.Name)) {
			d.addMCP(fmt.Sprintf("container name %q looks like an MCP server", c.Name))
		}
		if args := strings.ToLower(strings.Join(append(append([]string{}, c.Command...), c.Args...), " ")); isMCP(args) {
			d.addMCP("container args mention MCP")
		}
	}
	keys := make([]string, 0, len(p.Labels))
	for k := range p.Labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if isMCP(strings.ToLower(k)) || isMCP(strings.ToLower(p.Labels[k])) {
			d.addMCP(fmt.Sprintf("label %s=%s looks like an MCP server", k, p.Labels[k]))
		}
	}

	// Hosted LLM APIs, by env var name (and base-URL host only).
	for _, c := range containers {
		for _, e := range c.Env {
			src := ""
			if e.ValueFrom != nil && e.ValueFrom.SecretKeyRef != nil {
				src = " (from secret " + e.ValueFrom.SecretKeyRef.Name + ")"
			}
			if prov := providerForKey(e.Name); prov != "" {
				d.addProvider(prov, fmt.Sprintf("env %s%s → %s", e.Name, src, prov))
				continue
			}
			if isURLName(e.Name) && e.ValueFrom == nil {
				if host, prov := providerForURL(e.Value); prov != "" {
					d.addProvider(prov, fmt.Sprintf("env %s points at %s → %s", e.Name, host, prov))
				}
			}
		}
		for _, ef := range c.EnvFrom {
			kind, name := "", ""
			switch {
			case ef.SecretRef != nil:
				kind, name = "secret", ef.SecretRef.Name
			case ef.ConfigMapRef != nil:
				kind, name = "configmap", ef.ConfigMapRef.Name
			}
			if prov := providerForName(name); prov != "" {
				d.addProvider(prov, fmt.Sprintf("envFrom %s %s → %s", kind, name, prov))
			}
		}
	}

	// GPUs.
	for _, c := range p.Spec.Containers {
		reqs := gpuRequests(c)
		names := make([]string, 0, len(reqs))
		for res := range reqs {
			names = append(names, res)
		}
		sort.Strings(names)
		for _, res := range names {
			d.gpus += reqs[res]
			d.evidence = append(d.evidence, fmt.Sprintf("container %s requests %d %s", c.Name, reqs[res], res))
		}
	}
	return d
}

func (d *detection) setServer(framework, why string) {
	if d.framework == "" {
		d.framework = framework
	}
	if framework == d.framework {
		d.evidence = addUnique(d.evidence, why)
	}
}

func (d *detection) addMCP(why string) {
	d.mcp = true
	d.evidence = addUnique(d.evidence, why)
}

func (d *detection) addProvider(prov, why string) {
	d.providers = addUnique(d.providers, prov)
	d.evidence = addUnique(d.evidence, why)
}

// imageRepo lowercases an image reference and strips its tag and digest.
func imageRepo(image string) string {
	s := strings.ToLower(image)
	if i := strings.Index(s, "@"); i >= 0 {
		s = s[:i]
	}
	if i := strings.LastIndex(s, ":"); i > strings.LastIndex(s, "/") {
		s = s[:i]
	}
	return s
}

// entrypoint returns the program a container runs: the base name of its
// command (or of its first arg, when it only sets args), plus the module of
// `python -m <module>`. Flags and URLs are never treated as the program, so a
// client started with `--ollama-url http://ollama:11434` is not a server.
func entrypoint(c corev1.Container) []string {
	argv := append(append([]string{}, c.Command...), c.Args...)
	if len(argv) == 0 || strings.HasPrefix(argv[0], "-") || strings.Contains(argv[0], "://") {
		return nil
	}
	out := []string{strings.ToLower(path.Base(argv[0]))}
	if strings.HasPrefix(out[0], "python") {
		for i := 1; i+1 < len(argv); i++ {
			if argv[i] == "-m" {
				out = append(out, strings.ToLower(argv[i+1]))
				break
			}
		}
	}
	return out
}

func anyBounded(ss []string, tok string) bool {
	for _, s := range ss {
		if bounded(s, tok) {
			return true
		}
	}
	return false
}

// bounded reports whether tok appears in s delimited by non-alphanumerics.
func bounded(s, tok string) bool {
	for from := 0; ; {
		i := strings.Index(s[from:], tok)
		if i < 0 {
			return false
		}
		i += from
		end := i + len(tok)
		if (i == 0 || !alnum(s[i-1])) && (end == len(s) || !alnum(s[end])) {
			return true
		}
		from = i + 1
	}
}

func alnum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

// isMCP looks for "mcp" at the start of a word (mcp, mcp-server, mcpo) or the
// Model Context Protocol package scope.
func isMCP(s string) bool {
	if strings.Contains(s, "modelcontextprotocol") {
		return true
	}
	for from := 0; ; {
		i := strings.Index(s[from:], "mcp")
		if i < 0 {
			return false
		}
		i += from
		if i == 0 || !alnum(s[i-1]) {
			return true
		}
		from = i + 1
	}
}

var modelFlags = []string{"--model", "--model-id", "--model_id", "--model-name", "--model-path", "--served-model-name"}

// modelFromArgs finds the served model in a server's argv.
func modelFromArgs(argv []string) string {
	for i, a := range argv {
		for _, f := range modelFlags {
			if a == f && i+1 < len(argv) {
				return argv[i+1]
			}
			if strings.HasPrefix(a, f+"=") {
				return strings.TrimPrefix(a, f+"=")
			}
		}
	}
	for i, a := range argv {
		// vllm serve <model>
		if path.Base(a) == "vllm" && i+2 < len(argv) && argv[i+1] == "serve" && !strings.HasPrefix(argv[i+2], "-") {
			return argv[i+2]
		}
		// llama-server -m <file>
		if path.Base(a) == "llama-server" {
			for j := i + 1; j+1 < len(argv); j++ {
				if argv[j] == "-m" {
					return argv[j+1]
				}
			}
		}
	}
	return ""
}

func providerForKey(name string) string {
	for _, r := range keyRules {
		if strings.HasSuffix(r.name, "*") {
			if strings.HasPrefix(name, strings.TrimSuffix(r.name, "*")) {
				return r.provider
			}
		} else if name == r.name {
			return r.provider
		}
	}
	return ""
}

func isURLName(name string) bool {
	for _, s := range []string{"_BASE_URL", "_API_BASE", "_ENDPOINT", "_API_URL", "_HOST"} {
		if strings.HasSuffix(name, s) {
			return true
		}
	}
	return false
}

// providerForURL returns the host and provider of a known hosted-LLM URL.
func providerForURL(raw string) (string, string) {
	if raw == "" {
		return "", ""
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", ""
	}
	host := strings.ToLower(u.Hostname())
	return host, providerForHost(host)
}

func providerForHost(host string) string {
	for _, r := range hostRules {
		match := host == r.host || (strings.HasPrefix(r.host, ".") || strings.HasPrefix(r.host, "-")) && strings.HasSuffix(host, r.host)
		if !match {
			continue
		}
		if r.provider == "AWS Bedrock" && !strings.Contains(host, "bedrock") {
			continue
		}
		return r.provider
	}
	return ""
}

func providerForName(name string) string {
	n := strings.ToLower(name)
	for _, h := range secretHints {
		if strings.Contains(n, h.word) {
			return h.provider
		}
	}
	return ""
}

// gpuRequests returns the GPUs a container asks for, per resource name.
func gpuRequests(c corev1.Container) map[string]int64 {
	out := map[string]int64{}
	add := func(rl corev1.ResourceList) {
		for name, q := range rl {
			n := string(name)
			if !isGPU(n) {
				continue
			}
			if v := q.Value(); v > out[n] {
				out[n] = v
			}
		}
	}
	add(c.Resources.Requests)
	add(c.Resources.Limits)
	for k, v := range out {
		if v == 0 {
			delete(out, k)
		}
	}
	return out
}

func isGPU(name string) bool {
	return strings.HasSuffix(name, "/gpu") || strings.HasPrefix(name, "nvidia.com/mig-") || strings.HasPrefix(name, "gpu.intel.com/")
}
