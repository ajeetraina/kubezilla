package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ajeetraina/kubezilla/internal/llm"
)

// LLMPreset is a one-click model backend in the Settings view.
type LLMPreset struct {
	ID       string `json:"id"`
	Label    string `json:"label"`
	Provider string `json:"provider"` // anthropic | openai | gemini | ollama
	BaseURL  string `json:"baseURL"`
	Model    string `json:"model"`
	NeedsKey bool   `json:"needsKey"`
	KeyHint  string `json:"keyHint,omitempty"`
	Local    bool   `json:"local"`
	Docs     string `json:"docs,omitempty"`
}

// llmPresets are ordered: hosted first, then local runners, then "custom".
// Local runners all speak the OpenAI Chat Completions API.
var llmPresets = []LLMPreset{
	{ID: "anthropic", Label: "Anthropic Claude", Provider: "anthropic", BaseURL: "https://api.anthropic.com", Model: llm.DefaultModel, NeedsKey: true, KeyHint: "sk-ant-…", Docs: "https://docs.claude.com"},
	{ID: "openai", Label: "OpenAI", Provider: "openai", BaseURL: "https://api.openai.com/v1", Model: "gpt-4.1", NeedsKey: true, KeyHint: "sk-…", Docs: "https://platform.openai.com/docs"},
	{ID: "gemini", Label: "Google Gemini", Provider: "gemini", BaseURL: "https://generativelanguage.googleapis.com/v1beta", Model: "gemini-2.5-pro", NeedsKey: true, KeyHint: "AIza…", Docs: "https://ai.google.dev"},
	{ID: "huggingface", Label: "Hugging Face Inference", Provider: "openai", BaseURL: "https://router.huggingface.co/v1", Model: "meta-llama/Llama-3.3-70B-Instruct", NeedsKey: true, KeyHint: "hf_… (token with inference permission)", Docs: "https://huggingface.co/docs/inference-providers"},
	{ID: "docker-model-runner", Label: "Docker Model Runner", Provider: "openai", BaseURL: "http://localhost:12434/engines/v1", Model: "ai/llama3.2", Local: true, Docs: "https://docs.docker.com/ai/model-runner/"},
	{ID: "ollama", Label: "Ollama", Provider: "ollama", BaseURL: "http://localhost:11434", Model: "llama3.2", Local: true, Docs: "https://docs.ollama.com"},
	{ID: "lmstudio", Label: "LM Studio", Provider: "openai", BaseURL: "http://localhost:1234/v1", Local: true, Docs: "https://lmstudio.ai/docs/developer/openai-compat"},
	{ID: "vllm", Label: "vLLM", Provider: "openai", BaseURL: "http://localhost:8000/v1", Local: true, Docs: "https://docs.vllm.ai"},
	{ID: "custom", Label: "Any OpenAI-compatible endpoint", Provider: "openai", BaseURL: "http://localhost:8080/v1", Local: true},
}

func presetByID(id string) (LLMPreset, bool) {
	for _, p := range llmPresets {
		if p.ID == id {
			return p, true
		}
	}
	return LLMPreset{}, false
}

// LLMSettings is the model configuration chosen in the dashboard. It takes
// precedence over the environment (ANTHROPIC_API_KEY, --model, ...).
type LLMSettings struct {
	Preset   string `json:"preset"`
	Provider string `json:"provider"`
	BaseURL  string `json:"baseURL"`
	Model    string `json:"model"`
	APIKey   string `json:"apiKey,omitempty"`
	// Remember persists the settings (key included) to a 0600 file in the
	// user's config directory.
	Remember bool `json:"remember"`
}

// llmStore holds the dashboard's model settings.
type llmStore struct {
	mu   sync.RWMutex
	cur  *LLMSettings
	path string
}

func newLLMStore() *llmStore {
	s := &llmStore{}
	if dir, err := os.UserConfigDir(); err == nil {
		s.path = filepath.Join(dir, "kubezilla", "dashboard-llm.json")
		if b, err := os.ReadFile(s.path); err == nil {
			var st LLMSettings
			if json.Unmarshal(b, &st) == nil && st.Provider != "" {
				st.Remember = true
				s.cur = &st
			}
		}
	}
	return s
}

func (s *llmStore) get() *LLMSettings {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.cur == nil {
		return nil
	}
	c := *s.cur
	return &c
}

func (s *llmStore) set(st *LLMSettings) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cur = st
	if s.path == "" {
		return nil
	}
	if st == nil || !st.Remember {
		if err := os.Remove(s.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(st, "", "  ")
	return os.WriteFile(s.path, b, 0o600)
}

// provider returns the dashboard-configured provider, or the environment's.
func (s *Server) provider() (llm.Provider, error) {
	if st := s.llm.get(); st != nil {
		if err := s.modelAllowed(firstNonEmptyStr(st.Preset, st.Provider), st.BaseURL); err != nil {
			return nil, err
		}
		return llm.New(llm.Config{Provider: st.Provider, Model: st.Model, BaseURL: st.BaseURL, APIKey: st.APIKey})
	}
	if s.opts.NewProvider == nil {
		return nil, errors.New("no model configured — open Settings to pick one")
	}
	p, err := s.opts.NewProvider()
	if err != nil {
		return nil, err
	}
	if err := s.modelAllowed(p.Name(), envBaseURL(p)); err != nil {
		return nil, err
	}
	return p, nil
}

type llmSettingsView struct {
	Configured bool   `json:"configured"`
	Source     string `json:"source"` // dashboard | environment
	Preset     string `json:"preset,omitempty"`
	Provider   string `json:"provider,omitempty"`
	BaseURL    string `json:"baseURL,omitempty"`
	Model      string `json:"model,omitempty"`
	HasKey     bool   `json:"hasKey"`
	KeyHint    string `json:"keyHint,omitempty"`
	Remember   bool   `json:"remember"`
	Name       string `json:"name,omitempty"`
}

func maskKey(k string) string {
	if len(k) < 8 {
		return strings.Repeat("•", len(k))
	}
	return "••••" + k[len(k)-4:]
}

func (s *Server) handleLLMPresets(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, llmPresets)
}

func (s *Server) handleLLMSettingsGet(w http.ResponseWriter, _ *http.Request) {
	if st := s.llm.get(); st != nil {
		writeJSON(w, llmSettingsView{Configured: true, Source: "dashboard", Preset: st.Preset, Provider: st.Provider,
			BaseURL: st.BaseURL, Model: st.Model, HasKey: st.APIKey != "", KeyHint: maskKey(st.APIKey), Remember: st.Remember})
		return
	}
	v := llmSettingsView{Source: "environment"}
	if p, err := s.provider(); err == nil {
		v.Name = p.Name()
		v.Configured = envConfigured(p.Name())
	}
	writeJSON(w, v)
}

// handleLLMSettingsSet stores new settings. An empty apiKey keeps the stored
// key when the provider and endpoint are unchanged, so the UI never needs to
// read a key back.
func (s *Server) handleLLMSettingsSet(w http.ResponseWriter, r *http.Request) {
	var in struct {
		LLMSettings
		ClearKey bool `json:"clearKey"`
		Reset    bool `json:"reset"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if in.Reset {
		if err := s.llm.set(nil); err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		s.handleLLMSettingsGet(w, r)
		return
	}
	st := in.LLMSettings
	if p, ok := presetByID(st.Preset); ok && st.Provider == "" {
		st.Provider = p.Provider
	}
	switch st.Provider {
	case "anthropic", "openai", "gemini", "ollama", "mock":
	default:
		writeErr(w, http.StatusBadRequest, fmt.Errorf("unknown provider %q", st.Provider))
		return
	}
	if st.Model == "" && st.Provider != "mock" {
		writeErr(w, http.StatusBadRequest, errors.New("pick a model"))
		return
	}
	st.BaseURL = strings.TrimRight(strings.TrimSpace(st.BaseURL), "/")
	if err := s.modelAllowed(firstNonEmptyStr(st.Preset, st.Provider), st.BaseURL); err != nil {
		writeErr(w, http.StatusForbidden, err)
		return
	}
	if prev := s.llm.get(); st.APIKey == "" && !in.ClearKey && prev != nil && prev.Provider == st.Provider && prev.BaseURL == st.BaseURL {
		st.APIKey = prev.APIKey
	}
	if err := s.llm.set(&st); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	s.recordAudit(r.Context(), "UpdateModelSettings", st.Provider+" "+st.Model, nil)
	s.handleLLMSettingsGet(w, r)
}

func (s *Server) handleLLMTest(w http.ResponseWriter, r *http.Request) {
	p, err := s.provider()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	start := time.Now()
	resp, err := p.Complete(ctx, llm.Request{
		System:    "You are a connectivity check. Reply with a short greeting from KubeZilla.",
		Messages:  []llm.Message{{Role: llm.RoleUser, Content: "Say hello in five words or fewer."}},
		MaxTokens: 600,
	})
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, map[string]any{"provider": p.Name(), "model": resp.Model, "reply": strings.TrimSpace(resp.Text), "latencyMs": time.Since(start).Milliseconds()})
}

// handleLLMModels lists the models an endpoint serves, so the Settings view
// can offer a dropdown instead of a free-text guess.
func (s *Server) handleLLMModels(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Provider string `json:"provider"`
		BaseURL  string `json:"baseURL"`
		APIKey   string `json:"apiKey"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	in.BaseURL = strings.TrimRight(strings.TrimSpace(in.BaseURL), "/")
	if prev := s.llm.get(); in.APIKey == "" && prev != nil && prev.Provider == in.Provider && prev.BaseURL == in.BaseURL {
		in.APIKey = prev.APIKey
	}
	if in.APIKey == "" {
		in.APIKey = envKey(in.Provider, in.BaseURL)
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	models, err := listModels(ctx, in.Provider, in.BaseURL, in.APIKey)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, models)
}

func envKey(provider, baseURL string) string {
	switch provider {
	case "anthropic":
		return os.Getenv("ANTHROPIC_API_KEY")
	case "gemini":
		return firstEnv("GEMINI_API_KEY", "GOOGLE_API_KEY")
	case "openai":
		if strings.Contains(baseURL, "huggingface.co") {
			return firstEnv("HF_TOKEN", "HUGGING_FACE_HUB_TOKEN")
		}
		if strings.Contains(baseURL, "api.openai.com") {
			return os.Getenv("OPENAI_API_KEY")
		}
	}
	return ""
}

// envConfigured reports whether the environment holds what the provider
// needs; a hosted provider without its key is not usable.
func envConfigured(provider string) bool {
	switch provider {
	case "mock":
		return false
	case "ollama":
		return true
	case "openai":
		return firstEnv("OPENAI_API_KEY", "OPENAI_BASE_URL") != ""
	default:
		return envKey(provider, "") != ""
	}
}

func firstEnv(names ...string) string {
	for _, n := range names {
		if v := os.Getenv(n); v != "" {
			return v
		}
	}
	return ""
}

var modelsHTTP = &http.Client{Timeout: 15 * time.Second}

func listModels(ctx context.Context, provider, baseURL, key string) ([]string, error) {
	var url string
	hdr := http.Header{}
	switch provider {
	case "ollama":
		url = baseURL + "/api/tags"
	case "anthropic":
		url = baseURL + "/v1/models?limit=100"
		hdr.Set("x-api-key", key)
		hdr.Set("anthropic-version", "2023-06-01")
	case "gemini":
		url = baseURL + "/models?key=" + key
	default:
		url = baseURL + "/models"
		if key != "" {
			hdr.Set("Authorization", "Bearer "+key)
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header = hdr
	resp, err := modelsHTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("cannot reach %s — is it running? (%v)", baseURL, unwrapURLErr(err))
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("%s returned %d: %s", baseURL, resp.StatusCode, strings.TrimSpace(string(raw[:min(len(raw), 200)])))
	}
	var body struct {
		Data   []struct{ ID, Name string }    `json:"data"`
		Models []struct{ Name, Model string } `json:"models"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, fmt.Errorf("unexpected response from %s", url)
	}
	seen := map[string]bool{}
	var out []string
	add := func(id string) {
		id = strings.TrimPrefix(id, "models/")
		if id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	for _, m := range body.Data {
		add(firstNonEmptyStr(m.ID, m.Name))
	}
	for _, m := range body.Models {
		add(firstNonEmptyStr(m.Model, m.Name))
	}
	sort.Strings(out)
	return out, nil
}

func unwrapURLErr(err error) error {
	for {
		u := errors.Unwrap(err)
		if u == nil {
			return err
		}
		err = u
	}
}

func firstNonEmptyStr(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}
