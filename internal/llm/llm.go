// Package llm provides a provider-agnostic interface to large language models.
//
// KubeZilla treats the LLM as an untrusted reasoning engine: it is asked to
// produce a *structured* hypothesis and plan, never free-form shell. The
// default provider is Anthropic Claude; OpenAI, Gemini and a local Ollama are
// also supported, plus a deterministic Mock for tests and offline development.
package llm

import (
	"context"
	"fmt"
	"os"
	"strings"
)

// Role identifies who authored a message in a chat exchange.
type Role string

const (
	RoleSystem    Role = "system"
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
)

// Message is a single turn in a conversation with the model.
type Message struct {
	Role    Role
	Content string
}

// Request is a completion request.
type Request struct {
	System      string
	Messages    []Message
	MaxTokens   int
	Temperature float32
	// JSON, when true, asks the provider to return strict JSON. KubeZilla relies
	// on this so the model emits a typed RemediationPlan rather than prose.
	JSON bool
}

// Response is a completion result.
type Response struct {
	Text  string
	Model string
}

// Provider is the contract every LLM backend implements.
type Provider interface {
	// Name is a short identifier, e.g. "anthropic".
	Name() string
	// Complete runs a single completion.
	Complete(ctx context.Context, req Request) (*Response, error)
}

// Config selects and configures a provider.
type Config struct {
	// Model is the model id, e.g. "claude-opus-5-5". The provider is inferred
	// from the model prefix unless Provider is set explicitly.
	Model string
	// Provider forces a backend ("anthropic", "openai", "gemini", "ollama",
	// "mock"). Optional; inferred from Model when empty.
	Provider string
	// APIKey overrides the environment-derived key.
	APIKey string
	// BaseURL overrides the provider endpoint (useful for Ollama / proxies).
	BaseURL string
}

// DefaultModel is the recommended default: the latest, most capable Claude.
const DefaultModel = "claude-opus-5-5"

// New builds a Provider from config and environment, applying sensible defaults.
//
// Resolution order for the model: cfg.Model, then $KUBEZILLA_MODEL, then
// DefaultModel. The provider is inferred from the model name unless forced.
func New(cfg Config) (Provider, error) {
	model := cfg.Model
	if model == "" {
		model = os.Getenv("KUBEZILLA_MODEL")
	}
	if model == "" {
		model = DefaultModel
	}

	provider := cfg.Provider
	if provider == "" {
		provider = inferProvider(model)
	}

	switch provider {
	case "anthropic":
		return newAnthropic(model, cfg), nil
	case "openai":
		return newOpenAI(model, cfg), nil
	case "gemini":
		return newGemini(model, cfg), nil
	case "ollama":
		return newOllama(model, cfg), nil
	case "mock":
		return NewMock(), nil
	default:
		return nil, fmt.Errorf("unknown llm provider %q (model %q)", provider, model)
	}
}

// inferProvider guesses the backend from a model id.
func inferProvider(model string) string {
	m := strings.ToLower(model)
	switch {
	case strings.HasPrefix(m, "claude"), strings.Contains(m, "anthropic"):
		return "anthropic"
	case strings.HasPrefix(m, "gpt"), strings.HasPrefix(m, "o1"), strings.HasPrefix(m, "o3"):
		return "openai"
	case strings.HasPrefix(m, "gemini"):
		return "gemini"
	case strings.HasPrefix(m, "llama"), strings.HasPrefix(m, "mistral"), strings.HasPrefix(m, "qwen"), strings.HasPrefix(m, "phi"):
		return "ollama"
	case m == "mock", m == "":
		return "mock"
	default:
		// Default to Anthropic — the recommended provider.
		return "anthropic"
	}
}

// firstNonEmpty returns the first non-empty string, used for key/url resolution.
func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// stripThinking removes the <think>…</think> block that reasoning models
// (Qwen3, DeepSeek-R1, ...) served by local runners put before their answer.
func stripThinking(s string) string {
	for {
		start := strings.Index(s, "<think>")
		if start < 0 {
			break
		}
		end := strings.Index(s[start:], "</think>")
		if end < 0 {
			// Unterminated: the budget ran out mid-thought; drop it.
			s = s[:start]
			break
		}
		s = s[:start] + s[start+end+len("</think>"):]
	}
	return strings.TrimSpace(s)
}
