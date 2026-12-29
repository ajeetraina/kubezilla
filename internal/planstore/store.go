// Package planstore keeps proposed remediation plans on local disk between
// the moment an agent proposes them (kz mcp → propose_fix) and the moment a
// human approves them (kz fix apply <id>).
//
// Plans are one-shot: claiming a plan for apply removes it, so the same plan
// cannot be applied twice, and every plan expires after TTL. Files are 0600 in
// a 0700 directory under the user's config dir.
package planstore

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/ajeetraina/kubezilla/internal/remediation"
)

// TTL is how long a proposed plan stays approvable. After that the cluster
// may have moved on, so the plan must be proposed again.
const TTL = 30 * time.Minute

// ErrNotFound means there is no pending plan with that ID (never proposed,
// already applied, or expired and pruned).
var ErrNotFound = errors.New("plan not found — it was never proposed, was already applied, or expired")

// ErrExpired means the plan is older than TTL.
var ErrExpired = errors.New("plan expired — propose it again")

// Record is one proposed plan.
type Record struct {
	ID         string            `json:"id"`
	Strategy   string            `json:"strategy"`
	Namespace  string            `json:"namespace"`
	Deployment string            `json:"deployment"`
	Plan       *remediation.Plan `json:"plan"`
	Source     string            `json:"source"` // e.g. "mcp"
	Created    time.Time         `json:"created"`
	ExpiresAt  time.Time         `json:"expiresAt"`
}

// Store is a directory of plan files.
type Store struct {
	Dir string
	now func() time.Time
}

// DefaultDir is <user config dir>/kubezilla/plans.
func DefaultDir() (string, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "kubezilla", "plans"), nil
}

// Open returns a store rooted at dir ("" means DefaultDir).
func Open(dir string) (*Store, error) {
	if dir == "" {
		d, err := DefaultDir()
		if err != nil {
			return nil, err
		}
		dir = d
	}
	return &Store{Dir: dir, now: time.Now}, nil
}

var idPattern = regexp.MustCompile(`^[0-9a-f]{16}$`)

func newID() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func (s *Store) path(id string) (string, error) {
	if !idPattern.MatchString(id) {
		return "", fmt.Errorf("invalid plan id %q", id)
	}
	return filepath.Join(s.Dir, id+".json"), nil
}

// Save stores a new plan and returns its record (with ID and expiry set).
// Expired plans are pruned on the way.
func (s *Store) Save(strategy, namespace, deployment, source string, plan *remediation.Plan) (*Record, error) {
	if plan == nil {
		return nil, errors.New("nil plan")
	}
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return nil, err
	}
	s.Prune()
	id, err := newID()
	if err != nil {
		return nil, err
	}
	now := s.now().UTC()
	rec := &Record{ID: id, Strategy: strategy, Namespace: namespace, Deployment: deployment, Plan: plan,
		Source: source, Created: now, ExpiresAt: now.Add(TTL)}
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return nil, err
	}
	p, _ := s.path(id)
	tmp, err := os.CreateTemp(s.Dir, ".plan-*")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return nil, err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return nil, err
	}
	if err := tmp.Close(); err != nil {
		return nil, err
	}
	if err := os.Rename(tmp.Name(), p); err != nil {
		return nil, err
	}
	return rec, nil
}

// Get reads a pending plan without consuming it.
func (s *Store) Get(id string) (*Record, error) {
	p, err := s.path(id)
	if err != nil {
		return nil, err
	}
	return s.read(p)
}

func (s *Store) read(p string) (*Record, error) {
	data, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	var rec Record
	if err := json.Unmarshal(data, &rec); err != nil {
		return nil, fmt.Errorf("corrupt plan file %s: %w", p, err)
	}
	if rec.Plan == nil {
		return nil, fmt.Errorf("corrupt plan file %s: no plan", p)
	}
	if s.now().After(rec.ExpiresAt) {
		return &rec, ErrExpired
	}
	return &rec, nil
}

// Claim atomically takes a plan out of the store for apply. Only one caller
// can claim a given plan; afterwards it is gone.
func (s *Store) Claim(id string) (*Record, error) {
	p, err := s.path(id)
	if err != nil {
		return nil, err
	}
	claimed := p + ".claimed"
	if err := os.Rename(p, claimed); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	defer func() { _ = os.Remove(claimed) }()
	return s.read(claimed)
}

// List returns the pending, unexpired plans, newest first.
func (s *Store) List() ([]*Record, error) {
	entries, err := os.ReadDir(s.Dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []*Record
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || !idPattern.MatchString(id) {
			continue
		}
		if rec, err := s.Get(id); err == nil {
			out = append(out, rec)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Created.After(out[j].Created) })
	return out, nil
}

// Prune deletes expired plans and stale claim files.
func (s *Store) Prune() {
	entries, err := os.ReadDir(s.Dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		info, err := e.Info()
		if err != nil || e.IsDir() {
			continue
		}
		if s.now().Sub(info.ModTime()) > TTL && (strings.HasSuffix(e.Name(), ".json") || strings.HasSuffix(e.Name(), ".claimed")) {
			_ = os.Remove(filepath.Join(s.Dir, e.Name()))
		}
	}
}
