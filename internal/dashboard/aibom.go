package dashboard

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/ajeetraina/kubezilla/internal/aibom"
)

// handleAIBOM serves the AI inventory as JSON, or with ?format=cyclonedx as a
// downloadable CycloneDX 1.6 BOM.
func (s *Server) handleAIBOM(w http.ResponseWriter, r *http.Request) {
	inv, err := aibom.Scan(r.Context(), s.kc(r.Context()), r.URL.Query().Get("namespace"))
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	switch r.URL.Query().Get("format") {
	case "", "json":
		writeJSON(w, inv)
	case "cyclonedx":
		w.Header().Set("Content-Type", "application/vnd.cyclonedx+json; version=1.6")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="kubezilla-aibom-%s.cdx.json"`, time.Now().UTC().Format("20060102-150405")))
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		_ = enc.Encode(inv.CycloneDX())
	default:
		writeErr(w, http.StatusBadRequest, fmt.Errorf("unknown format %q (want json or cyclonedx)", r.URL.Query().Get("format")))
	}
}
