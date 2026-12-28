package planstore

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ajeetraina/kubezilla/internal/remediation"
)

func plan() *remediation.Plan {
	return &remediation.Plan{Summary: "roll back web", Risk: remediation.RiskLow}
}

func TestSaveGetClaim(t *testing.T) {
	s, _ := Open(filepath.Join(t.TempDir(), "plans"))
	rec, err := s.Save("image-pull-rollback", "shop", "web", "mcp", plan())
	if err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(filepath.Join(s.Dir, rec.ID+".json"))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("plan file should be 0600: %v %v", err, st)
	}
	if dst, _ := os.Stat(s.Dir); dst.Mode().Perm() != 0o700 {
		t.Errorf("plan dir should be 0700, got %v", dst.Mode().Perm())
	}
	got, err := s.Get(rec.ID)
	if err != nil || got.Plan.Summary != "roll back web" || got.Deployment != "web" {
		t.Fatalf("get: %v %+v", err, got)
	}
	if l, _ := s.List(); len(l) != 1 {
		t.Errorf("want 1 pending plan, got %d", len(l))
	}
	if _, err := s.Claim(rec.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Claim(rec.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("a plan can be claimed once, second claim got %v", err)
	}
	if l, _ := s.List(); len(l) != 0 {
		t.Errorf("claimed plans leave the store, got %d", len(l))
	}
}

func TestExpiry(t *testing.T) {
	s, _ := Open(t.TempDir())
	rec, _ := s.Save("x", "shop", "web", "mcp", plan())
	s.now = func() time.Time { return time.Now().Add(TTL + time.Minute) }
	if _, err := s.Get(rec.ID); !errors.Is(err, ErrExpired) {
		t.Errorf("want ErrExpired, got %v", err)
	}
	if _, err := s.Claim(rec.ID); !errors.Is(err, ErrExpired) {
		t.Errorf("an expired plan cannot be applied, got %v", err)
	}
}

func TestRejectsPathTraversal(t *testing.T) {
	s, _ := Open(t.TempDir())
	for _, id := range []string{"../../etc/passwd", "", "ABCDEF0123456789", "0123"} {
		if _, err := s.Get(id); err == nil || errors.Is(err, ErrNotFound) {
			t.Errorf("id %q should be rejected as invalid, got %v", id, err)
		}
	}
}
