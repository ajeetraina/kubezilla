package sandbox

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ajeetraina/kubezilla/internal/kube"
	"github.com/ajeetraina/kubezilla/internal/remediation"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
)

// Outcome is how a plan run ended.
type Outcome string

const (
	OutcomeVerified   Outcome = "verified"    // applied and verified healthy
	OutcomeRolledBack Outcome = "rolled-back" // applied, failed verify, reverted
	OutcomeFailed     Outcome = "failed"      // could not apply (nothing changed, or rollback failed)
)

// Event is one step of a run, for live progress (CLI lines, dashboard timeline).
type Event struct {
	Time    time.Time `json:"time"`
	Kind    string    `json:"kind"` // mint | apply | scope | verify | rollback | revoke | done | error
	Message string    `json:"message"`
	OK      bool      `json:"ok"`
}

// RunOptions tune a run. Zero values are sensible defaults.
type RunOptions struct {
	// Stable is how long pods must stay healthy after the rollout completes.
	Stable time.Duration
	// NewDynamic builds the scoped client; tests may override it.
	NewDynamic func(*rest.Config) (dynamic.Interface, error)
}

// Run executes a validated plan the safe way: mint a throwaway identity that
// holds only the plan's RBAC, apply every action with it, prove the identity
// cannot do anything else, verify, roll back on failure, and always revoke.
//
// It reports each step to report as it happens. The returned error explains a
// non-verified outcome.
func Run(ctx context.Context, clients *kube.Clients, plan *remediation.Plan, opts RunOptions, report func(Event)) (Outcome, error) {
	if report == nil {
		report = func(Event) {}
	}
	emit := func(kind string, ok bool, format string, a ...any) {
		report(Event{Time: time.Now(), Kind: kind, OK: ok, Message: fmt.Sprintf(format, a...)})
	}
	if opts.Stable == 0 {
		opts.Stable = 30 * time.Second
	}
	if opts.NewDynamic == nil {
		opts.NewDynamic = func(c *rest.Config) (dynamic.Interface, error) { return dynamic.NewForConfig(c) }
	}
	if err := plan.Validate(); err != nil {
		emit("error", false, "refusing an invalid plan: %v", err)
		return OutcomeFailed, err
	}
	ns := plan.Actions[0].Target.Namespace
	for _, a := range plan.Actions {
		if a.Target.Namespace != ns || ns == "" {
			err := errors.New("every action must target the same namespace")
			emit("error", false, "%v", err)
			return OutcomeFailed, err
		}
	}

	var rules []remediation.RBAC
	for _, a := range plan.Actions {
		rules = append(rules, a.RBAC)
	}
	if n := SweepStale(ctx, clients.Typed, ns); n > 0 {
		emit("revoke", true, "cleaned up %d orphaned remediation identit%s from an interrupted run", n, map[bool]string{true: "y", false: "ies"}[n == 1])
	}
	creds, err := MintScoped(ctx, clients.Typed, clients.Config, ns, rules, 10*time.Minute)
	if err != nil {
		emit("error", false, "could not create scoped credentials: %v", err)
		return OutcomeFailed, err
	}
	defer func() {
		cctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if rerr := creds.Revoke(cctx); rerr != nil {
			emit("revoke", false, "could not revoke ServiceAccount %s: %v", creds.ServiceAccount, rerr)
		} else {
			emit("revoke", true, "ServiceAccount %s revoked", creds.ServiceAccount)
		}
	}()
	emit("mint", true, "ServiceAccount %s may only %s — token expires %s",
		creds.ServiceAccount, describeRBAC(rules), creds.ExpiresAt.Local().Format("15:04:05"))

	dyn, err := opts.NewDynamic(creds.Config)
	if err != nil {
		emit("error", false, "%v", err)
		return OutcomeFailed, err
	}
	for i, a := range plan.Actions {
		if err := remediation.Apply(ctx, dyn, a); err != nil {
			emit("apply", false, "%s failed: %v", a.Explain, err)
			// Undo whatever was already applied.
			rollback(ctx, dyn, plan.Actions[:i], emit)
			return OutcomeFailed, err
		}
		emit("apply", true, "%s", a.Explain)
	}

	if err := proveScoped(ctx, dyn, ns); err != nil {
		emit("scope", false, "%v", err)
		rollback(ctx, dyn, plan.Actions, emit)
		return OutcomeRolledBack, err
	}
	emit("scope", true, "the same token was refused when it tried to list pods — least privilege holds")

	target := plan.Verify.Target
	timeout := time.Duration(plan.Verify.TimeoutSeconds) * time.Second
	emit("verify", true, "verifying: rollout of %s/%s must complete and stay healthy for %s", target.Namespace, target.Name, opts.Stable)
	if verr := remediation.WaitRolloutHealthy(ctx, clients.Typed, target.Namespace, target.Name, timeout, opts.Stable); verr != nil {
		emit("verify", false, "verify failed: %v", verr)
		if !rollback(ctx, dyn, plan.Actions, emit) {
			return OutcomeFailed, fmt.Errorf("verify failed (%v) and rollback failed", verr)
		}
		return OutcomeRolledBack, verr
	}
	emit("done", true, "verified: %s/%s is healthy with no restarts", target.Namespace, target.Name)
	return OutcomeVerified, nil
}

func rollback(ctx context.Context, dyn dynamic.Interface, applied []remediation.Action, emit func(string, bool, string, ...any)) bool {
	ok := true
	// The parent context may be cancelled (timeout); rollback must still run.
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	for i := len(applied) - 1; i >= 0; i-- {
		rb := applied[i].Rollback
		if err := remediation.Apply(rctx, dyn, *rb); err != nil {
			emit("rollback", false, "rollback failed: %s: %v", rb.Explain, err)
			ok = false
			continue
		}
		emit("rollback", true, "rolled back: %s", rb.Explain)
	}
	return ok
}

var podsGVR = schema.GroupVersionResource{Version: "v1", Resource: "pods"}

// proveScoped checks that the scoped token really is scoped: it must not be
// able to read anything the plan did not ask for.
func proveScoped(ctx context.Context, dyn dynamic.Interface, ns string) error {
	_, err := dyn.Resource(podsGVR).Namespace(ns).List(ctx, metav1.ListOptions{Limit: 1})
	switch {
	case apierrors.IsForbidden(err):
		return nil
	case err == nil:
		return errors.New("the scoped token could list pods — its RBAC is broader than the plan declared; rolling back")
	default:
		return fmt.Errorf("least-privilege check: %w", err)
	}
}

func describeRBAC(rules []remediation.RBAC) string {
	var parts []string
	for _, r := range rules {
		res := r.Resource
		if len(r.ResourceNames) > 0 {
			res += "/" + strings.Join(r.ResourceNames, ",")
		}
		parts = append(parts, strings.Join(r.Verbs, "+")+" "+res)
	}
	return strings.Join(parts, "; ")
}
