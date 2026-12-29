package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

// openAIProvider talks to the OpenAI (and OpenAI-compatible) Chat Completions API.
type openAIProvider struct {
	model   string
	apiKey  string
	baseURL string
	http    *http.Client
}

func newOpenAI(model string, cfg Config) *openAIProvider {
	return &openAIProvider{
		model:   model,
		apiKey:  firstNonEmpty(cfg.APIKey, os.Getenv("OPENAI_API_KEY")),
		baseURL: strings.TrimRight(firstNonEmpty(cfg.BaseURL, os.Getenv("OPENAI_BASE_URL"), defaultOpenAIBaseURL), "/"),
		http:    &http.Client{Timeout: 120 * time.Second},
	}
}

// defaultOpenAIBaseURL is OpenAI itself. Any other base URL is an
// OpenAI-compatible server (Docker Model Runner, LM Studio, vLLM, Hugging Face,
// llama.cpp, ...), where an API key is optional.
const defaultOpenAIBaseURL = "https://api.openai.com/v1"

func (p *openAIProvider) Name() string { return "openai" }

type openAIReq struct {
	Model          string          `json:"model"`
	Messages       []openAIMessage `json:"messages"`
	MaxTokens      int             `json:"max_tokens,omitempty"`
	Temperature    float32         `json:"temperature,omitempty"`
	ResponseFormat *openAIFormat   `json:"response_format,omitempty"`
	Stream         bool            `json:"stream,omitempty"`
}

type openAIMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type openAIFormat struct {
	Type string `json:"type"`
}

type openAIResp struct {
	Choices []struct {
		Message openAIMessage `json:"message"`
	} `json:"choices"`
	Model string `json:"model"`
	Error *struct {
		Message string `json:"message"`
		Type    string `json:"type"`
	} `json:"error"`
}

func (p *openAIProvider) Complete(ctx context.Context, req Request) (*Response, error) {
	if p.apiKey == "" && p.baseURL == defaultOpenAIBaseURL {
		return nil, fmt.Errorf("openai: OPENAI_API_KEY is not set")
	}

	msgs := make([]openAIMessage, 0, len(req.Messages)+1)
	if req.System != "" {
		msgs = append(msgs, openAIMessage{Role: "system", Content: req.System})
	}
	for _, m := range req.Messages {
		msgs = append(msgs, openAIMessage{Role: string(m.Role), Content: m.Content})
	}

	body := openAIReq{
		Model:       p.model,
		Messages:    msgs,
		MaxTokens:   req.MaxTokens,
		Temperature: req.Temperature,
	}
	if req.JSON {
		body.ResponseFormat = &openAIFormat{Type: "json_object"}
	}
	out, status, err := p.send(ctx, body)
	if err != nil && body.ResponseFormat != nil && strings.Contains(err.Error(), "response_format") {
		// Some OpenAI-compatible servers reject JSON mode; the prompt still
		// asks for JSON, so retry without it.
		body.ResponseFormat = nil
		out, status, err = p.send(ctx, body)
	}
	if err != nil {
		return nil, err
	}
	if len(out.Choices) == 0 {
		return nil, fmt.Errorf("openai: empty response (status %d)", status)
	}
	model := out.Model
	if model == "" || strings.Contains(model, ".gguf") || strings.HasPrefix(model, "/") {
		model = p.model // local runners may report a file path
	}
	return &Response{Text: stripThinking(out.Choices[0].Message.Content), Model: model}, nil
}

func (p *openAIProvider) send(ctx context.Context, body openAIReq) (*openAIResp, int, error) {
	buf, err := json.Marshal(body)
	if err != nil {
		return nil, 0, err
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.baseURL+"/chat/completions", bytes.NewReader(buf))
	if err != nil {
		return nil, 0, err
	}
	httpReq.Header.Set("content-type", "application/json")
	if p.apiKey != "" {
		httpReq.Header.Set("authorization", "Bearer "+p.apiKey)
	}

	resp, err := p.http.Do(httpReq)
	if err != nil {
		return nil, 0, fmt.Errorf("openai: request to %s failed: %w", p.baseURL, err)
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(resp.Body)
	var out openAIResp
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, resp.StatusCode, fmt.Errorf("openai: decode response (status %d): %s", resp.StatusCode, snippet(raw))
	}
	if out.Error != nil {
		return nil, resp.StatusCode, fmt.Errorf("openai: %s", out.Error.Message)
	}
	return &out, resp.StatusCode, nil
}

// snippet trims a raw error body for display.
func snippet(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	return s
}
