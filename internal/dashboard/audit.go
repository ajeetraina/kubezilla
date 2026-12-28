package dashboard

import (
	"log"
	"sync"
	"time"
)

// AuditEntry records one action taken from the dashboard.
type AuditEntry struct {
	Time   time.Time `json:"time"`
	Action string    `json:"action"`
	Target string    `json:"target"`
	User   string    `json:"user,omitempty"`
	Result string    `json:"result"`
	Error  string    `json:"error,omitempty"`
}

// auditLog keeps the most recent entries in memory and mirrors each one to
// the process log, so actions survive in `kz dashboard` output even after the
// in-memory ring rolls over.
type auditLog struct {
	mu      sync.Mutex
	entries []AuditEntry
	max     int
}

func newAuditLog(max int) *auditLog { return &auditLog{max: max} }

func (a *auditLog) record(action, target string, err error) { a.recordAs("", action, target, err) }

// recordAs records an action taken by a signed-in user (OIDC mode).
func (a *auditLog) recordAs(user, action, target string, err error) {
	e := AuditEntry{Time: time.Now().UTC(), Action: action, Target: target, User: user, Result: "ok"}
	if err != nil {
		e.Result, e.Error = "failed", err.Error()
	}
	if user != "" {
		log.Printf("audit: user=%q action=%s target=%s result=%s %s", e.User, e.Action, e.Target, e.Result, e.Error)
	} else {
		log.Printf("audit: action=%s target=%s result=%s %s", e.Action, e.Target, e.Result, e.Error)
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	a.entries = append(a.entries, e)
	if len(a.entries) > a.max {
		a.entries = a.entries[len(a.entries)-a.max:]
	}
}

// list returns entries newest first.
func (a *auditLog) list() []AuditEntry {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]AuditEntry, len(a.entries))
	for i, e := range a.entries {
		out[len(a.entries)-1-i] = e
	}
	return out
}
