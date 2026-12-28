package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/ajeetraina/kubezilla/internal/llm"
)

// sseWriter writes Server-Sent Events, flushing after each one so the
// browser sees them immediately. Safe for concurrent use.
type sseWriter struct {
	mu  sync.Mutex
	w   http.ResponseWriter
	rc  *http.ResponseController
	err error
}

func newSSE(w http.ResponseWriter) *sseWriter {
	h := w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no") // don't let a reverse proxy buffer the stream
	w.WriteHeader(http.StatusOK)
	s := &sseWriter{w: w, rc: http.NewResponseController(w)}
	_ = s.rc.Flush()
	return s
}

// send writes one event; an empty name is the default "message" event.
func (s *sseWriter) send(event string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	var sb strings.Builder
	if event != "" {
		fmt.Fprintf(&sb, "event: %s\n", event)
	}
	fmt.Fprintf(&sb, "data: %s\n\n", b)
	if _, err := s.w.Write([]byte(sb.String())); err != nil {
		s.err = err
		return err
	}
	if err := s.rc.Flush(); err != nil {
		s.err = err
	}
	return s.err
}

// streamChat answers a chat turn as SSE: a "meta" event, one default event
// per text delta ({"delta": "..."}), then "done" with the full reply, or
// "error". Closing the connection (the UI's Stop button) cancels the model
// call through ctx.
func (s *Server) streamChat(ctx context.Context, w http.ResponseWriter, provider llm.Provider, req llm.Request, contextBytes int) {
	out := newSSE(w)
	_ = out.send("meta", map[string]any{"model": provider.Name(), "contextBytes": contextBytes})
	start := time.Now()
	resp, err := llm.Stream(ctx, provider, req, func(delta string) {
		_ = out.send("", map[string]string{"delta": delta})
	})
	if err != nil {
		_ = out.send("error", map[string]string{"error": err.Error()})
		return
	}
	model := resp.Model
	if model == "" {
		model = provider.Name()
	}
	_ = out.send("done", map[string]any{"reply": resp.Text, "model": model, "latencyMs": time.Since(start).Milliseconds(), "contextBytes": contextBytes})
}
