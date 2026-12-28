//go:build !windows

package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os/exec"

	"github.com/ajeetraina/kubezilla/internal/governance"

	"github.com/coder/websocket"
	"github.com/creack/pty"
)

// handleSbxExec opens an interactive shell in a Docker Sandbox: `sbx exec
// -it` on a local pseudo-terminal, bridged to the browser terminal with the
// same messages the pod shell uses. sbx starts a stopped sandbox first.
func (s *Server) handleSbxExec(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !sbxName.MatchString(name) {
		writeErr(w, http.StatusBadRequest, errors.New("bad sandbox name"))
		return
	}
	target := "docker-sandbox " + name
	if !s.allow(w, r, governance.ActionExec, target) {
		return
	}
	path, err := s.sbx.lookPath("sbx")
	if err != nil || !s.sbx.local {
		writeErr(w, http.StatusFailedDependency, errors.New(s.sbx.status().Reason))
		return
	}
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{OriginPatterns: []string{r.Host}})
	if err != nil {
		return
	}
	defer conn.CloseNow()
	conn.SetReadLimit(1 << 20)
	s.recordAudit(r.Context(), "ExecDockerSandbox", target, nil)

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "exec", "-it", name, "sh", "-c",
		`if command -v bash >/dev/null 2>&1; then exec bash -l; else exec sh -l; fi`)
	tty, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: 120, Rows: 32})
	if err != nil {
		_ = conn.Close(websocket.StatusInternalError, err.Error())
		return
	}
	defer tty.Close()

	go func() {
		defer cancel()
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
				if _, err := tty.Write([]byte(m.Data)); err != nil {
					return
				}
			case "resize":
				if m.Cols > 0 && m.Rows > 0 {
					_ = pty.Setsize(tty, &pty.Winsize{Cols: m.Cols, Rows: m.Rows})
				}
			}
		}
	}()

	out := &wsWriter{ctx: ctx, conn: conn}
	buf := make([]byte, 32<<10)
	for {
		n, rerr := tty.Read(buf)
		if n > 0 {
			if _, werr := out.Write(buf[:n]); werr != nil {
				break
			}
		}
		if rerr != nil {
			break
		}
	}
	_ = cmd.Wait()
	_ = conn.Close(websocket.StatusNormalClosure, "session ended")
}
