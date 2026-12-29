package dashboard

import (
	"fmt"
	"net/http"
	"os"

	"github.com/ajeetraina/kubezilla/internal/audit"
	"github.com/ajeetraina/kubezilla/internal/governance"
	"github.com/ajeetraina/kubezilla/internal/llm"
)

// allow checks that changes are enabled and that the policy permits an
// action. On refusal it writes a 403 naming the rule and audits the denial.
func (s *Server) allow(w http.ResponseWriter, r *http.Request, action, target string) bool {
	if !s.opts.EnableActions {
		writeErr(w, http.StatusForbidden, errActionsDisabled)
		return false
	}
	if d := s.policy.Action(action); !d.Allowed {
		s.recordAudit(r.Context(), actionName(action), target, d.Err())
		writeErr(w, http.StatusForbidden, d.Err())
		return false
	}
	return true
}

func actionName(a string) string {
	return map[string]string{
		governance.ActionExec: "ExecShell", governance.ActionApply: "Apply", governance.ActionDelete: "Delete",
		governance.ActionScale: "Scale", governance.ActionFix: "Fix", governance.ActionSandboxCreate: "CreateSandbox",
	}[a]
}

// modelAllowed applies the policy's model rules to a provider.
func (s *Server) modelAllowed(id, baseURL string) error {
	d := s.policy.Model(id, baseURL)
	if !d.Allowed {
		s.audit.record("UseModel", firstNonEmptyStr(id, "model")+" "+baseURL, d.Err())
	}
	return d.Err()
}

// envBaseURL is the endpoint an environment-configured provider talks to.
func envBaseURL(p llm.Provider) string {
	switch p.Name() {
	case "openai":
		return os.Getenv("OPENAI_BASE_URL")
	case "ollama":
		if h := os.Getenv("OLLAMA_HOST"); h != "" {
			return h
		}
		return "http://localhost:11434"
	}
	return ""
}

type governanceView struct {
	Policy    *governance.Policy `json:"policy"`
	Audit     auditSummary       `json:"audit"`
	Decisions []audit.Entry      `json:"decisions"`
	Actions   map[string]bool    `json:"actions"`
}

type auditSummary struct {
	Path       string `json:"path"`
	Persistent bool   `json:"persistent"`
	Entries    int    `json:"entries"`
	Denied     int    `json:"denied"`
	Failed     int    `json:"failed"`
}

// handleGovernance shows the active policy, what it allows and recent
// decisions (denials and failures first-class).
func (s *Server) handleGovernance(w http.ResponseWriter, r *http.Request) {
	me := ""
	if s.opts.OIDC != nil {
		me = userOf(r.Context()).Name // on a shared dashboard each user sees their own decisions
	}
	v := governanceView{Policy: s.policy, Decisions: []audit.Entry{}, Actions: map[string]bool{}}
	for _, a := range []string{governance.ActionExec, governance.ActionApply, governance.ActionDelete,
		governance.ActionScale, governance.ActionFix, governance.ActionSandboxCreate} {
		v.Actions[a] = s.opts.EnableActions && s.policy.Action(a).Allowed
	}
	v.Audit.Path = s.audit.log.Path()
	v.Audit.Persistent = v.Audit.Path != ""
	for _, e := range s.audit.list() {
		if s.opts.OIDC != nil && e.Actor != me {
			continue
		}
		v.Audit.Entries++
		switch e.Result {
		case audit.ResultDenied:
			v.Audit.Denied++
		case audit.ResultFailed:
			v.Audit.Failed++
		}
		if len(v.Decisions) < 100 {
			v.Decisions = append(v.Decisions, e)
		}
	}
	writeJSON(w, v)
}

// policySummary is a one-line description for the top bar.
func (s *Server) policySummary() string {
	p := s.policy
	name := p.Metadata.Name
	if name == "" {
		name = "unnamed"
	}
	return fmt.Sprintf("%s (%s)", name, p.Source)
}
