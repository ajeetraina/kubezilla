package mcpserver

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// AuditEntry is one line of the MCP audit log.
type AuditEntry struct {
	Time       time.Time      `json:"time"`
	Tool       string         `json:"tool"`
	Args       map[string]any `json:"args,omitempty"`
	Status     string         `json:"status"` // ok | error | denied
	Error      string         `json:"error,omitempty"`
	DurationMS int64          `json:"durationMs"`
	// PlanID links a propose_fix call to the later `kz fix apply`.
	PlanID string `json:"planId,omitempty"`
}

// Auditor appends entries to a JSONL file. A nil *Auditor discards entries.
type Auditor struct {
	mu   sync.Mutex
	path string
}

// DefaultAuditPath is <user config dir>/kubezilla/mcp-audit.jsonl.
func DefaultAuditPath() (string, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "kubezilla", "mcp-audit.jsonl"), nil
}

// NewAuditor returns an auditor writing to path ("" means DefaultAuditPath).
func NewAuditor(path string) (*Auditor, error) {
	if path == "" {
		p, err := DefaultAuditPath()
		if err != nil {
			return nil, err
		}
		path = p
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	return &Auditor{path: path}, nil
}

// Path is where entries are written.
func (a *Auditor) Path() string {
	if a == nil {
		return ""
	}
	return a.path
}

// Record appends one entry. Errors are returned but callers usually only log
// them: an unwritable audit log must not take the cluster view down with it.
func (a *Auditor) Record(e AuditEntry) error {
	if a == nil {
		return nil
	}
	if e.Time.IsZero() {
		e.Time = time.Now().UTC()
	}
	e.Args = redact(e.Args)
	line, err := json.Marshal(e)
	if err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	f, err := os.OpenFile(a.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(append(line, '\n')); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// redact drops values whose key looks like a credential. No current tool
// takes one, but a future tool or a hostile client might send one anyway.
func redact(args map[string]any) map[string]any {
	if len(args) == 0 {
		return nil
	}
	out := make(map[string]any, len(args))
	for k, v := range args {
		lk := strings.ToLower(k)
		for _, s := range []string{"token", "secret", "password", "key", "credential", "auth"} {
			if strings.Contains(lk, s) {
				v = "[redacted]"
				break
			}
		}
		out[k] = v
	}
	return out
}
