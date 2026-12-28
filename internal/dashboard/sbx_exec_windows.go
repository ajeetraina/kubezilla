//go:build windows

package dashboard

import (
	"errors"
	"net/http"
)

// handleSbxExec is not available on Windows yet: use `sbx exec -it NAME bash`
// in a terminal.
func (s *Server) handleSbxExec(w http.ResponseWriter, _ *http.Request) {
	writeErr(w, http.StatusNotImplemented, errors.New("the in-browser terminal for Docker Sandboxes is not available on Windows yet; run: sbx exec -it <name> bash"))
}
