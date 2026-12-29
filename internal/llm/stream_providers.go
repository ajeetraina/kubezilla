package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// ---- Anthropic: Messages API with stream:true (Server-Sent Events) ----

func (p *anthropicProvider) Stream(ctx context.Context, req Request, onDelta func(string)) (*Response, error) {
	httpReq, err := p.newRequest(ctx, req, true)
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("accept", "text/event-stream")
	resp, err := streamClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("anthropic: request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		var out anthropicResp
		if json.Unmarshal(raw, &out) == nil && out.Error != nil {
			return nil, fmt.Errorf("anthropic: %s: %s", out.Error.Type, out.Error.Message)
		}
		return nil, fmt.Errorf("anthropic: unexpected status %d: %s", resp.StatusCode, snippet(raw))
	}

	var (
		text   strings.Builder
		model  = p.model
		apiErr error
	)
	err = sseData(resp.Body, func(data string) bool {
		var ev struct {
			Type    string `json:"type"`
			Message struct {
				Model string `json:"model"`
			} `json:"message"`
			Delta struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"delta"`
			Error *struct {
				Type    string `json:"type"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal([]byte(data), &ev) != nil {
			return true
		}
		switch ev.Type {
		case "message_start":
			if ev.Message.Model != "" {
				model = ev.Message.Model
			}
		case "content_block_delta":
			if ev.Delta.Type == "text_delta" && ev.Delta.Text != "" {
				text.WriteString(ev.Delta.Text)
				onDelta(ev.Delta.Text)
			}
		case "error":
			if ev.Error != nil {
				apiErr = fmt.Errorf("anthropic: %s: %s", ev.Error.Type, ev.Error.Message)
			}
			return false
		case "message_stop":
			return false
		}
		return true
	})
	if apiErr != nil {
		return nil, apiErr
	}
	if err != nil {
		return nil, fmt.Errorf("anthropic: read stream: %w", err)
	}
	return &Response{Text: text.String(), Model: model}, nil
}

// ---- OpenAI and OpenAI-compatible: stream:true (Server-Sent Events) ----

func (p *openAIProvider) Stream(ctx context.Context, req Request, onDelta func(string)) (*Response, error) {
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
	body := openAIReq{Model: p.model, Messages: msgs, MaxTokens: req.MaxTokens, Temperature: req.Temperature, Stream: true}
	if req.JSON {
		body.ResponseFormat = &openAIFormat{Type: "json_object"}
	}
	buf, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.baseURL+"/chat/completions", bytes.NewReader(buf))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("content-type", "application/json")
	httpReq.Header.Set("accept", "text/event-stream")
	if p.apiKey != "" {
		httpReq.Header.Set("authorization", "Bearer "+p.apiKey)
	}
	resp, err := streamClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("openai: request to %s failed: %w", p.baseURL, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		var out openAIResp
		if json.Unmarshal(raw, &out) == nil && out.Error != nil {
			return nil, fmt.Errorf("openai: %s", out.Error.Message)
		}
		return nil, fmt.Errorf("openai: unexpected status %d: %s", resp.StatusCode, snippet(raw))
	}

	f := newThinkFilter(onDelta)
	model := ""
	var apiErr error
	err = sseData(resp.Body, func(data string) bool {
		if strings.TrimSpace(data) == "[DONE]" {
			return false
		}
		var ev struct {
			Model   string `json:"model"`
			Choices []struct {
				Delta struct {
					Content string `json:"content"`
				} `json:"delta"`
			} `json:"choices"`
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal([]byte(data), &ev) != nil {
			return true
		}
		if ev.Error != nil {
			apiErr = fmt.Errorf("openai: %s", ev.Error.Message)
			return false
		}
		if ev.Model != "" {
			model = ev.Model
		}
		for _, c := range ev.Choices {
			if c.Delta.Content != "" {
				f.write(c.Delta.Content)
			}
		}
		return true
	})
	f.flush()
	if apiErr != nil {
		return nil, apiErr
	}
	if err != nil {
		return nil, fmt.Errorf("openai: read stream: %w", err)
	}
	if model == "" || strings.Contains(model, ".gguf") || strings.HasPrefix(model, "/") {
		model = p.model
	}
	return &Response{Text: f.text(), Model: model}, nil
}

// ---- Ollama: /api/chat with stream:true (newline-delimited JSON) ----

func (p *ollamaProvider) Stream(ctx context.Context, req Request, onDelta func(string)) (*Response, error) {
	msgs := make([]openAIMessage, 0, len(req.Messages)+1)
	if req.System != "" {
		msgs = append(msgs, openAIMessage{Role: "system", Content: req.System})
	}
	for _, m := range req.Messages {
		msgs = append(msgs, openAIMessage{Role: string(m.Role), Content: m.Content})
	}
	body := ollamaReq{Model: p.model, Messages: msgs, Stream: true}
	if req.JSON {
		body.Format = "json"
	}
	buf, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.baseURL+"/api/chat", bytes.NewReader(buf))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("content-type", "application/json")
	resp, err := streamClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("ollama: request failed (is ollama running at %s?): %w", p.baseURL, err)
	}
	defer resp.Body.Close()

	f := newThinkFilter(onDelta)
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var ev struct {
			Message openAIMessage `json:"message"`
			Done    bool          `json:"done"`
			Error   string        `json:"error"`
		}
		if err := json.Unmarshal(line, &ev); err != nil {
			return nil, fmt.Errorf("ollama: decode stream (status %d): %s", resp.StatusCode, snippet(line))
		}
		if ev.Error != "" {
			return nil, fmt.Errorf("ollama: %s", ev.Error)
		}
		if ev.Message.Content != "" {
			f.write(ev.Message.Content)
		}
		if ev.Done {
			break
		}
	}
	f.flush()
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("ollama: read stream: %w", err)
	}
	return &Response{Text: f.text(), Model: p.model}, nil
}

// ---- Mock: streams its reply word by word, for tests and offline demos ----

func (m *Mock) Stream(ctx context.Context, req Request, onDelta func(string)) (*Response, error) {
	resp, err := m.Complete(ctx, req)
	if err != nil {
		return nil, err
	}
	words := strings.SplitAfter(resp.Text, " ")
	for _, w := range words {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		onDelta(w)
	}
	return resp, nil
}
