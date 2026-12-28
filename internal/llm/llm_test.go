package llm

import (
	"context"
	"testing"
)

func TestInferProvider(t *testing.T) {
	cases := map[string]string{
		"claude-opus-5-5":   "anthropic",
		"claude-sonnet-5-5": "anthropic",
		"gpt-4o":            "openai",
		"o3-mini":           "openai",
		"gemini-2.5-pro":    "gemini",
		"llama3.1":          "ollama",
		"mock":              "mock",
		"something-weird":   "anthropic", // default to recommended provider
	}
	for model, want := range cases {
		if got := inferProvider(model); got != want {
			t.Errorf("inferProvider(%q) = %q, want %q", model, got, want)
		}
	}
}

func TestNew_DefaultsToAnthropicClaude(t *testing.T) {
	t.Setenv("KUBEZILLA_MODEL", "")
	p, err := New(Config{})
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}
	if p.Name() != "anthropic" {
		t.Errorf("default provider = %q, want anthropic", p.Name())
	}
}

func TestMockProvider_JSON(t *testing.T) {
	m := NewMock()
	resp, err := m.Complete(context.Background(), Request{JSON: true})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text == "" {
		t.Fatal("mock returned empty JSON")
	}
}

func TestStripThinking(t *testing.T) {
	cases := map[string]string{
		"<think>\nhmm\n</think>\n\nHello":     "Hello",
		"plain answer":                        "plain answer",
		"<think>never finished":               "",
		"a<think>x</think>b<think>y</think>c": "abc",
	}
	for in, want := range cases {
		if got := stripThinking(in); got != want {
			t.Errorf("stripThinking(%q) = %q, want %q", in, got, want)
		}
	}
}
