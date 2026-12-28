package dashboard

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ajeetraina/kubezilla/internal/aibom"
)

func TestAIBOM(t *testing.T) {
	s := testServer(t, false)
	rec := do(t, s, "GET", "/api/aibom", nil)
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var inv aibom.Inventory
	if err := json.Unmarshal(rec.Body.Bytes(), &inv); err != nil {
		t.Fatal(err)
	}
	if inv.Summary[aibom.CategoryAgent] != 1 || len(inv.Items) != 1 || inv.Items[0].Name != "docker-sbx" {
		t.Errorf("want the one sandbox, got %+v", inv)
	}

	rec = do(t, s, "GET", "/api/aibom?format=cyclonedx", nil)
	if rec.Code != 200 {
		t.Fatalf("cyclonedx status %d: %s", rec.Code, rec.Body)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/vnd.cyclonedx+json") {
		t.Errorf("content type %q", ct)
	}
	if cd := rec.Header().Get("Content-Disposition"); !strings.Contains(cd, "attachment") || !strings.Contains(cd, ".cdx.json") {
		t.Errorf("content disposition %q", cd)
	}
	var bom map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &bom); err != nil {
		t.Fatal(err)
	}
	if bom["bomFormat"] != "CycloneDX" || bom["specVersion"] != "1.6" {
		t.Errorf("not a CycloneDX 1.6 BOM: %v %v", bom["bomFormat"], bom["specVersion"])
	}

	if rec := do(t, s, "GET", "/api/aibom?format=xml", nil); rec.Code != 400 {
		t.Errorf("unknown format: want 400, got %d", rec.Code)
	}
}
