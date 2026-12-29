package dashboard

import (
	"github.com/ajeetraina/kubezilla/internal/governance"

	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/coder/websocket"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/remotecommand"
)

// shellCommand starts the best shell the image has.
var shellCommand = []string{"/bin/sh", "-c",
	"TERM=xterm-256color; export TERM; if command -v bash >/dev/null 2>&1; then exec bash -il; else exec sh -i; fi"}

// termMsg is what the browser sends: keystrokes or a resize.
type termMsg struct {
	Type string `json:"type"` // "stdin" | "resize"
	Data string `json:"data,omitempty"`
	Cols uint16 `json:"cols,omitempty"`
	Rows uint16 `json:"rows,omitempty"`
}

// handlePodExec bridges a browser terminal (xterm.js over WebSocket) to an
// interactive shell in a container, like `kubectl exec -it`.
func (s *Server) handlePodExec(w http.ResponseWriter, r *http.Request) {
	ns, name := r.PathValue("namespace"), r.PathValue("name")
	container := r.URL.Query().Get("container")
	target := fmt.Sprintf("Pod %s/%s", ns, name)
	if container != "" {
		target += " container " + container
	}
	if !s.allow(w, r, governance.ActionExec, target) {
		return
	}

	// WebSockets are exempt from CORS: insist the page that opened this one
	// is the dashboard itself.
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{OriginPatterns: []string{r.Host}})
	if err != nil {
		return
	}
	defer conn.CloseNow()
	conn.SetReadLimit(1 << 20)
	s.recordAudit(r.Context(), "ExecShell", target, nil)

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	kc := s.kc(r.Context())
	req := kc.Typed.CoreV1().RESTClient().Post().Resource("pods").Namespace(ns).Name(name).SubResource("exec").
		VersionedParams(&corev1.PodExecOptions{
			Container: container, Command: shellCommand,
			Stdin: true, Stdout: true, Stderr: true, TTY: true,
		}, scheme.ParameterCodec)

	exec, err := newExecutor(kc.Config, req.URL())
	if err != nil {
		_ = conn.Close(websocket.StatusInternalError, err.Error())
		return
	}

	stdinR, stdinW := newPipe()
	sizes := &sizeQueue{ch: make(chan remotecommand.TerminalSize, 4)}
	out := &wsWriter{ctx: ctx, conn: conn}

	// Browser → container.
	go func() {
		defer cancel()
		defer stdinW.Close()
		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			var m termMsg
			if json.Unmarshal(data, &m) != nil {
				continue
			}
			switch m.Type {
			case "stdin":
				if _, err := stdinW.Write([]byte(m.Data)); err != nil {
					return
				}
			case "resize":
				if m.Cols > 0 && m.Rows > 0 {
					sizes.push(remotecommand.TerminalSize{Width: m.Cols, Height: m.Rows})
				}
			}
		}
	}()

	err = exec.StreamWithContext(ctx, remotecommand.StreamOptions{
		Stdin: stdinR, Stdout: out, Stderr: out, Tty: true, TerminalSizeQueue: sizes,
	})
	sizes.close()
	if err != nil && !errors.Is(err, context.Canceled) {
		_, _ = out.Write([]byte("\r\n\x1b[31m" + err.Error() + "\x1b[0m\r\n"))
		_ = conn.Close(websocket.StatusNormalClosure, "exec ended")
		return
	}
	_ = conn.Close(websocket.StatusNormalClosure, "session ended")
}

var errActionsDisabled = errors.New("the dashboard is read-only; restart it without --read-only to manage the cluster")

// newExecutor prefers the WebSocket exec protocol and falls back to SPDY for
// older API servers.
func newExecutor(cfg *rest.Config, u *url.URL) (remotecommand.Executor, error) {
	spdy, err := remotecommand.NewSPDYExecutor(cfg, http.MethodPost, u)
	if err != nil {
		return nil, err
	}
	ws, err := remotecommand.NewWebSocketExecutor(cfg, http.MethodGet, u.String())
	if err != nil {
		return spdy, nil
	}
	return remotecommand.NewFallbackExecutor(ws, spdy, func(err error) bool {
		return err != nil
	})
}

// wsWriter sends terminal output to the browser as binary frames.
type wsWriter struct {
	ctx  context.Context
	conn *websocket.Conn
	mu   sync.Mutex
}

func (w *wsWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	ctx, cancel := context.WithTimeout(w.ctx, 10*time.Second)
	defer cancel()
	if err := w.conn.Write(ctx, websocket.MessageBinary, p); err != nil {
		return 0, err
	}
	return len(p), nil
}

// sizeQueue feeds terminal resizes to the exec stream.
type sizeQueue struct {
	ch   chan remotecommand.TerminalSize
	once sync.Once
}

func (q *sizeQueue) push(s remotecommand.TerminalSize) {
	defer func() { _ = recover() }() // closed after the session ends
	select {
	case q.ch <- s:
	default:
	}
}

func (q *sizeQueue) Next() *remotecommand.TerminalSize {
	s, ok := <-q.ch
	if !ok {
		return nil
	}
	return &s
}

func (q *sizeQueue) close() { q.once.Do(func() { close(q.ch) }) }

// newPipe is an io.Pipe; named for readability at the call site.
func newPipe() (*io.PipeReader, *io.PipeWriter) { return io.Pipe() }
