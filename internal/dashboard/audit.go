package dashboard

import (
	"errors"
	"log"
	"net/http"
	"os"
	"strconv"

	"github.com/ajeetraina/kubezilla/internal/audit"
	"github.com/ajeetraina/kubezilla/internal/governance"
)

// auditLog is the dashboard's view of the hash-chained audit trail: every
// action (allowed, failed or denied by policy) is sealed into the chain and
// mirrored to the process log.
type auditLog struct {
	log   *audit.Log
	actor string
}

func newAuditLog(l *audit.Log, actor string) *auditLog {
	if l == nil {
		l, _ = audit.Open("", 500)
	}
	return &auditLog{log: l, actor: actor}
}

// record audits a plain action by the person running the dashboard.
func (a *auditLog) record(action, target string, err error) { a.recordAs("", action, target, err) }

// recordAs audits an action by a signed-in user (OIDC mode); an empty user
// means the person running the dashboard.
func (a *auditLog) recordAs(user, action, target string, err error) {
	e := audit.Entry{Action: action, Target: target, Actor: user}
	if err != nil {
		e.Result, e.Error = audit.ResultFailed, err.Error()
		var de *governance.DeniedError
		if errors.As(err, &de) {
			e.Result, e.Rule = audit.ResultDenied, de.Decision.Rule
		}
	}
	a.recordEntry(e)
}

// recordEntry audits a fully described entry.
func (a *auditLog) recordEntry(e audit.Entry) {
	if e.Source == "" {
		e.Source = "dashboard"
	}
	if e.Actor == "" {
		e.Actor = a.actor
	}
	sealed, err := a.log.Append(e)
	if err != nil {
		log.Printf("audit: could not persist entry: %v", err)
	}
	log.Printf("audit: #%d action=%s target=%s result=%s %s%s", sealed.Seq, sealed.Action, sealed.Target, sealed.Result, sealed.Rule, prefixed(" ", sealed.Error))
}

func (a *auditLog) list() []audit.Entry { return a.log.Recent() }

func prefixed(p, s string) string {
	if s == "" {
		return ""
	}
	return p + s
}

// handleAuditExport downloads the audit trail as JSONL, CloudEvents or OTLP.
// With a file-backed log the whole verified chain is exported; otherwise the
// in-memory entries.
func (s *Server) handleAuditExport(w http.ResponseWriter, r *http.Request) {
	format := r.URL.Query().Get("format")
	entries := []audit.Entry{}
	verified := false
	if s.opts.OIDC != nil {
		// A shared dashboard exports only the signed-in user's own entries;
		// the operator exports the full chain with kz audit export.
		me := userOf(r.Context()).Name
		rec := s.audit.list()
		for i := len(rec) - 1; i >= 0; i-- {
			if rec[i].Actor == me {
				entries = append(entries, rec[i])
			}
		}
		verified = true
	} else if p := s.audit.log.Path(); p != "" {
		f, err := os.Open(p)
		if err == nil {
			entries, err = audit.ReadAll(f)
			f.Close()
			if err != nil {
				writeErr(w, http.StatusConflict, err)
				return
			}
			verified = true
		}
	}
	if !verified {
		rec := s.audit.list()
		for i := len(rec) - 1; i >= 0; i-- {
			entries = append(entries, rec[i])
		}
	}
	ext := map[string]string{audit.FormatOTLP: "otlp.json", audit.FormatCloudEvents: "cloudevents.jsonl"}[format]
	if ext == "" {
		ext = "jsonl"
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition", `attachment; filename="kubezilla-audit.`+ext+`"`)
	w.Header().Set("X-KubeZilla-Audit-Entries", strconv.Itoa(len(entries)))
	if err := audit.Write(w, format, entries); err != nil {
		writeErr(w, http.StatusBadRequest, err)
	}
}

// handleAuditVerify checks the chain on disk.
func (s *Server) handleAuditVerify(w http.ResponseWriter, _ *http.Request) {
	p := s.audit.log.Path()
	out := map[string]any{"path": p, "persistent": p != ""}
	if p == "" {
		out["ok"] = true
		out["message"] = "the audit trail is kept in memory only (started with --audit-file \"\")"
		writeJSON(w, out)
		return
	}
	f, err := os.Open(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			out["ok"], out["entries"] = true, 0
			writeJSON(w, out)
			return
		}
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	defer f.Close()
	res, err := audit.Verify(f, nil)
	out["entries"], out["lastHash"] = res.Entries, res.LastHash
	out["ok"] = err == nil
	if err != nil {
		out["message"] = err.Error()
	}
	writeJSON(w, out)
}
