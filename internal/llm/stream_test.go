package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestThinkFilterAcrossChunks(t *testing.T) {
	cases := []struct {
		chunks []string
		want   string
	}{
		{[]string{"<thi", "nk>\nhmm", " still</th", "ink>\n\nHel", "lo"}, "Hello"},
		{[]string{"plain ", "answer"}, "plain answer"},
		{[]string{"a <", "b> c"}, "a <b> c"}, // a "<" that is not a tag passes through
		{[]string{"<think>never finished"}, ""},
		{[]string{"x<think>y</think>z"}, "xz"},
		{[]string{"ends with <"}, "ends with <"},
	}
	for _, c := range cases {
		var got strings.Builder
		f := newThinkFilter(func(s string) { got.WriteString(s) })
		for _, ch := range c.chunks {
			f.write(ch)
		}
		f.flush()
		if got.String() != c.want {
			t.Errorf("%q: streamed %q, want %q", c.chunks, got.String(), c.want)
		}
		if f.text() != strings.TrimSpace(c.want) {
			t.Errorf("%q: text() %q, want %q", c.chunks, f.text(), c.want)
		}
	}
}

// sseServer replies to any request with the given SSE events, flushing each.
func sseServer(t *testing.T, check func(*http.Request, map[string]any), events ...string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &body)
		if check != nil {
			check(r, body)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, e := range events {
			fmt.Fprint(w, e)
			w.(http.Flusher).Flush()
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func collect(t *testing.T, p Provider) (string, *Response) {
	t.Helper()
	var deltas []string
	resp, err := Stream(context.Background(), p, Request{System: "sys", Messages: []Message{{Role: RoleUser, Content: "hi"}}}, func(s string) { deltas = append(deltas, s) })
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(deltas, "|"), resp
}

func TestAnthropicStream(t *testing.T) {
	srv := sseServer(t, func(r *http.Request, body map[string]any) {
		if body["stream"] != true || r.Header.Get("x-api-key") != "k" {
			t.Errorf("not a streaming request: %v", body)
		}
	},
		"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"model\":\"claude-x\"}}\n\n",
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"Hel\"}}\n\n",
		"event: ping\ndata: {\"type\":\"ping\"}\n\n",
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"lo\"}}\n\n",
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
	)
	deltas, resp := collect(t, newAnthropic("claude-x", Config{APIKey: "k", BaseURL: srv.URL}))
	if deltas != "Hel|lo" || resp.Text != "Hello" || resp.Model != "claude-x" {
		t.Errorf("deltas %q, resp %+v", deltas, resp)
	}
}

func TestAnthropicStreamError(t *testing.T) {
	srv := sseServer(t, nil,
		"event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"Overloaded\"}}\n\n")
	_, err := newAnthropic("claude-x", Config{APIKey: "k", BaseURL: srv.URL}).Stream(context.Background(), Request{}, func(string) {})
	if err == nil || !strings.Contains(err.Error(), "Overloaded") {
		t.Errorf("want overloaded error, got %v", err)
	}
}

func TestOpenAIStreamStripsThinking(t *testing.T) {
	srv := sseServer(t, func(r *http.Request, body map[string]any) {
		if body["stream"] != true || r.URL.Path != "/v1/chat/completions" {
			t.Errorf("bad request %s %v", r.URL.Path, body)
		}
	},
		"data: {\"model\":\"ai/qwen3\",\"choices\":[{\"delta\":{\"role\":\"assistant\"}}]}\n\n",
		"data: {\"choices\":[{\"delta\":{\"content\":\"<think>\"}}]}\n\n",
		"data: {\"choices\":[{\"delta\":{\"content\":\"pondering\"}}]}\n\n",
		"data: {\"choices\":[{\"delta\":{\"content\":\"</think>\\n\\nPod \"}}]}\n\n",
		"data: {\"choices\":[{\"delta\":{\"content\":\"is fine.\"}}]}\n\n",
		"data: [DONE]\n\n",
	)
	deltas, resp := collect(t, newOpenAI("ai/qwen3", Config{BaseURL: srv.URL + "/v1"}))
	if deltas != "Pod |is fine." || resp.Text != "Pod is fine." || resp.Model != "ai/qwen3" {
		t.Errorf("deltas %q, resp %+v", deltas, resp)
	}
}

func TestOpenAIStreamHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"error":{"message":"bad key"}}`)
	}))
	defer srv.Close()
	_, err := newOpenAI("gpt-x", Config{APIKey: "x", BaseURL: srv.URL}).Stream(context.Background(), Request{}, func(string) {})
	if err == nil || !strings.Contains(err.Error(), "bad key") {
		t.Errorf("want bad key error, got %v", err)
	}
}

func TestOllamaStream(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["stream"] != true || r.URL.Path != "/api/chat" {
			t.Errorf("bad request %s %v", r.URL.Path, body)
		}
		for _, c := range []string{"<think>x</think>", "Hi", " there"} {
			b, _ := json.Marshal(map[string]any{"message": map[string]string{"role": "assistant", "content": c}, "done": false})
			fmt.Fprintf(w, "%s\n", b)
			w.(http.Flusher).Flush()
		}
		fmt.Fprint(w, `{"message":{"role":"assistant","content":""},"done":true}`+"\n")
	}))
	defer srv.Close()
	deltas, resp := collect(t, newOllama("llama3", Config{BaseURL: srv.URL}))
	if deltas != "Hi| there" || resp.Text != "Hi there" {
		t.Errorf("deltas %q, resp %+v", deltas, resp)
	}
}

// nonStreaming hides Mock's Stream method, so Stream must fall back.
type nonStreaming struct{ Provider }

func TestStreamFallsBackToComplete(t *testing.T) {
	deltas, resp := collect(t, nonStreaming{&Mock{Reply: "one shot"}})
	if deltas != "one shot" || resp.Text != "one shot" {
		t.Errorf("deltas %q, resp %+v", deltas, resp)
	}
}

func TestGeminiIsNotAStreamer(t *testing.T) {
	if _, ok := Provider(newGemini("gemini-x", Config{})).(Streamer); ok {
		t.Error("gemini should use the non-streaming fallback")
	}
}
