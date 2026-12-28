package dashboard

import (
	"github.com/ajeetraina/kubezilla/internal/audit"

	"github.com/ajeetraina/kubezilla/internal/governance"

	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/ajeetraina/kubezilla/internal/kube"
	"github.com/ajeetraina/kubezilla/internal/remediation"
	"github.com/ajeetraina/kubezilla/internal/sandbox"
)

// fixJob is one "Fix it" request: a typed plan held server-side (so the
// browser can approve it but never alter it) and, once approved, its run.
type fixJob struct {
	ID         string              `json:"id"`
	Strategy   string              `json:"strategy"`
	Namespace  string              `json:"namespace"`
	Deployment string              `json:"deployment"`
	Plan       *remediation.Plan   `json:"plan"`
	State      string              `json:"state"` // planned | running | verified | rolled-back | failed
	Error      string              `json:"error,omitempty"`
	Events     []sandbox.Event     `json:"events"`
	Created    time.Time           `json:"created"`
	run        func(*fixJob) error // overridable in tests
	kc         *kube.Clients       // the approver's clients (impersonating in OIDC mode)
	user       string              // the approver, for the audit log
}

type fixStore struct {
	mu   sync.Mutex
	jobs map[string]*fixJob
}

const fixPlanTTL = 30 * time.Minute

func newFixStore() *fixStore { return &fixStore{jobs: map[string]*fixJob{}} }

func (f *fixStore) add(j *fixJob) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for id, old := range f.jobs {
		if time.Since(old.Created) > fixPlanTTL && old.State != "running" {
			delete(f.jobs, id)
		}
	}
	f.jobs[j.ID] = j
}

// expirePlanned drops plans not yet approved, e.g. after a context switch,
// so a plan compiled against one cluster can never be applied to another.
func (f *fixStore) expirePlanned() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for id, j := range f.jobs {
		if j.State == "planned" {
			delete(f.jobs, id)
		}
	}
}

// snapshot returns a copy safe to encode while a run appends events.
func (f *fixStore) snapshot(id string) (fixJob, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	j, ok := f.jobs[id]
	if !ok {
		return fixJob{}, false
	}
	c := *j
	c.Events = append(make([]sandbox.Event, 0, len(j.Events)), j.Events...)
	return c, true
}

func newID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// handleFixPlan compiles a typed plan for a finding's resource. It never
// changes the cluster, so it is allowed in read-only mode too.
func (s *Server) handleFixPlan(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Kind      string `json:"kind"`
		Namespace string `json:"namespace"`
		Name      string `json:"name"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&in); err != nil || in.Namespace == "" || in.Name == "" {
		writeErr(w, http.StatusBadRequest, errors.New("kind, namespace and name are required"))
		return
	}
	ctx := r.Context()
	depName, err := remediation.ResolveDeployment(ctx, s.kc(ctx).Typed, in.Kind, in.Namespace, in.Name)
	if err != nil {
		writeJSON(w, map[string]any{"plan": nil, "reason": err.Error()})
		return
	}
	wl, err := remediation.LoadWorkload(ctx, s.kc(ctx).Typed, in.Namespace, depName)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	plan, strategy, ok := remediation.PlanFor(wl)
	if !ok {
		writeJSON(w, map[string]any{"plan": nil, "deployment": depName,
			"reason": fmt.Sprintf("No safe automatic fix matches deployment %s/%s. KubeZilla only applies narrow, reversible fixes (probe port, image rollback, memory bump, image digest pinning). Ask the pod in Chat for next steps.", in.Namespace, depName)})
		return
	}
	j := &fixJob{ID: newID(), Strategy: strategy, Namespace: in.Namespace, Deployment: depName, Plan: plan,
		State: "planned", Events: []sandbox.Event{}, Created: time.Now()}
	s.fixes.add(j)
	writeJSON(w, j)
}

// handleFixApply runs an approved plan in the background.
func (s *Server) handleFixApply(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if snap, ok := s.fixes.snapshot(id); ok {
		if d := s.policy.Strategy(snap.Strategy); !d.Allowed {
			s.audit.record("Fix:"+snap.Strategy, fmt.Sprintf("deployments %s/%s", snap.Namespace, snap.Deployment), d.Err())
			writeErr(w, http.StatusForbidden, d.Err())
			return
		}
	}
	if !s.allow(w, r, governance.ActionFix, "plan "+id) {
		return
	}
	s.fixes.mu.Lock()
	j, ok := s.fixes.jobs[id]
	if !ok {
		s.fixes.mu.Unlock()
		writeErr(w, http.StatusNotFound, errors.New("plan not found or expired — compile it again"))
		return
	}
	if j.State != "planned" {
		s.fixes.mu.Unlock()
		writeErr(w, http.StatusConflict, fmt.Errorf("this plan is already %s", j.State))
		return
	}
	for _, other := range s.fixes.jobs {
		if other != j && other.State == "running" && other.Namespace == j.Namespace && other.Deployment == j.Deployment {
			s.fixes.mu.Unlock()
			writeErr(w, http.StatusConflict, fmt.Errorf("a fix for %s/%s is already running", j.Namespace, j.Deployment))
			return
		}
	}
	if time.Since(j.Created) > fixPlanTTL {
		s.fixes.mu.Unlock()
		writeErr(w, http.StatusGone, errors.New("this plan is too old to apply — compile it again"))
		return
	}
	j.State = "running"
	j.kc, j.user = s.kc(r.Context()), userOf(r.Context()).Name
	run := j.run
	if run == nil {
		run = s.runFix
	}
	s.fixes.mu.Unlock()

	go func() {
		err := run(j)
		s.fixes.mu.Lock()
		if err != nil {
			j.Error = err.Error()
		}
		s.fixes.mu.Unlock()
	}()
	snap, _ := s.fixes.snapshot(id)
	writeJSON(w, snap)
}

// runFix is the real executor: the same path `kz demo` uses. The change is
// stamped with the plan, strategy, approver and the short-lived identity that
// applied it, and the audit entry records the same.
func (s *Server) runFix(j *fixJob) error {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()
	kc := j.kc
	if kc == nil {
		kc = s.kc(ctx)
	}
	approver := j.user
	if approver == "" {
		approver = s.opts.Actor
	}
	entry := audit.Entry{Plan: j.ID, Strategy: j.Strategy, Actor: j.user, Target: fmt.Sprintf("deployments %s/%s", j.Namespace, j.Deployment)}
	opts := sandbox.RunOptions{TrustDomain: s.opts.TrustDomain, Attribution: map[string]string{
		remediation.AnnotationPlan:       j.ID,
		remediation.AnnotationStrategy:   j.Strategy,
		remediation.AnnotationApprovedBy: approver,
	}}
	outcome, err := sandbox.Run(ctx, kc, j.Plan, opts, func(e sandbox.Event) {
		s.fixes.mu.Lock()
		j.Events = append(j.Events, e)
		if e.Identity != "" {
			entry.Identity, entry.SPIFFE = e.Identity, e.SPIFFE
		}
		s.fixes.mu.Unlock()
	})
	s.fixes.mu.Lock()
	j.State = string(outcome)
	s.fixes.mu.Unlock()
	entry.Action = "Fix:" + j.Strategy + "→" + string(outcome)
	if err != nil {
		entry.Result, entry.Error = audit.ResultFailed, err.Error()
	}
	s.audit.recordEntry(entry)
	return err
}

func (s *Server) handleFixStatus(w http.ResponseWriter, r *http.Request) {
	snap, ok := s.fixes.snapshot(r.PathValue("id"))
	if !ok {
		writeErr(w, http.StatusNotFound, errors.New("plan not found or expired"))
		return
	}
	writeJSON(w, snap)
}
