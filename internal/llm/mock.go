package llm

import (
	"context"
	"strings"
)

// Mock is a deterministic, offline provider used for tests, demos and CI.
// It does not call any network and returns plausible structured output so the
// full KubeZilla loop can run without API keys.
type Mock struct {
	// Reply, when set, is returned verbatim. Otherwise a heuristic reply is used.
	Reply string
}

// NewMock returns a Mock provider.
func NewMock() *Mock { return &Mock{} }

func (m *Mock) Name() string { return "mock" }

// Complete returns canned, deterministic output. When JSON is requested it
// returns a minimal valid root-cause hypothesis so downstream parsing works.
func (m *Mock) Complete(_ context.Context, req Request) (*Response, error) {
	if m.Reply != "" {
		return &Response{Text: m.Reply, Model: "mock"}, nil
	}

	if req.JSON {
		// A safe, generic hypothesis. Real providers produce specific plans.
		return &Response{Text: `{
  "summary": "Heuristic diagnosis (mock provider — no LLM configured)",
  "rootCause": "See the findings above; configure an LLM provider for AI-ranked root cause.",
  "confidence": 0.4,
  "recommendation": "Set ANTHROPIC_API_KEY (or another provider) and re-run for a precise remediation plan."
}`, Model: "mock"}, nil
	}

	prompt := strings.ToLower(lastUser(req))
	switch {
	case strings.Contains(prompt, "crashloop"):
		return &Response{Text: "The container is crash-looping. Check the readiness/liveness probe configuration and the application logs for a startup error.", Model: "mock"}, nil
	default:
		return &Response{Text: "Mock provider: configure a real LLM (Claude recommended) for AI-powered analysis.", Model: "mock"}, nil
	}
}

func lastUser(req Request) string {
	for i := len(req.Messages) - 1; i >= 0; i-- {
		if req.Messages[i].Role == RoleUser {
			return req.Messages[i].Content
		}
	}
	return req.System
}
