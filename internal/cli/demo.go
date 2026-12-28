package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"time"

	"github.com/ajeetraina/kubezilla/internal/agent"
	"github.com/ajeetraina/kubezilla/internal/analyzer"
	"github.com/ajeetraina/kubezilla/internal/kube"
	"github.com/ajeetraina/kubezilla/internal/remediation"
	"github.com/ajeetraina/kubezilla/internal/sandbox"

	"github.com/spf13/cobra"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
)

const (
	demoNamespace  = "kubezilla-demo"
	demoDeployment = "checkout"
	demoLabel      = "kubezilla.dev/demo"
)

func newDemoCommand(gf *globalFlags) *cobra.Command {
	var yes, keep bool
	var ns string
	cmd := &cobra.Command{
		Use:   "demo",
		Short: "Break a workload on purpose and watch KubeZilla fix it, end to end",
		Long: `Deploys a deliberately broken workload into its own namespace on your
current cluster (kind works great), then runs the full KubeZilla loop live:

  detect → diagnose → typed plan → approval → act (scoped, short-lived
  credentials) → verify (auto-rollback on failure) → re-scan → clean up

Nothing outside the demo namespace is touched. No LLM key is required; with
one configured, the diagnosis step also shows the model's root cause.`,
		Example: `  kind create cluster --name kubezilla-demo
  kz demo`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if !yes && !isTerminal(os.Stdin) {
				return errors.New("stdin is not a terminal: pass --yes to approve the plan non-interactively")
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt)
			defer stop()
			return runDemo(ctx, gf, ns, yes, keep)
		},
	}
	cmd.Flags().StringVar(&ns, "demo-namespace", demoNamespace, "namespace to create for the demo")
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "approve the remediation plan without prompting")
	cmd.Flags().BoolVar(&keep, "keep", false, "keep the demo namespace afterwards")
	return cmd
}

func runDemo(ctx context.Context, gf *globalFlags, ns string, yes, keep bool) (err error) {
	clients, err := gf.clients()
	if err != nil {
		return err
	}
	typed := clients.Typed

	fmt.Printf("🦖 KubeZilla demo — cluster context: %s\n", currentContext(gf.kubeconfig))

	// ── 1. Break something ────────────────────────────────────────────────
	step(1, "Deploying a broken workload")
	if err := createDemoNamespace(ctx, clients, ns); err != nil {
		return err
	}
	if !keep {
		defer func() {
			fmt.Printf("\n🧹 Deleting namespace %s (use --keep to leave it)\n", ns)
			cctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if derr := typed.CoreV1().Namespaces().Delete(cctx, ns, metav1.DeleteOptions{}); derr != nil && !apierrors.IsNotFound(derr) && err == nil {
				err = fmt.Errorf("cleanup: %w", derr)
			}
		}()
	}
	if _, err := typed.AppsV1().Deployments(ns).Create(ctx, brokenCheckout(ns), metav1.CreateOptions{}); err != nil {
		return fmt.Errorf("create deployment: %w", err)
	}
	fmt.Printf("   deployment %s/%s: app listens on :3000, liveness probe checks :8080\n", ns, demoDeployment)

	// ── 2. Detect ─────────────────────────────────────────────────────────
	step(2, "Waiting for KubeZilla's analyzers to catch it (≈30–60s)")
	scope := analyzer.Scope{Namespace: ns}
	finding, err := waitForCrashLoop(ctx, typed, scope, 4*time.Minute)
	if err != nil {
		return err
	}
	fmt.Printf("   %s %s  %s  (restarts: %s, probe: %s)\n", severityIcon(finding.Severity), finding.Reason,
		finding.Resource, finding.Details["restartCount"], finding.Details["livenessProbe"])

	// ── 3. Diagnose ───────────────────────────────────────────────────────
	step(3, "Diagnosing")
	provider, err := gf.newProvider()
	if err != nil {
		return err
	}
	if d, derr := agent.New(typed, provider).Diagnose(ctx, scope); derr == nil {
		who := provider.Name()
		if d.Model != "" {
			who = d.Model
		}
		fmt.Printf("   🧠 %s\n      model: %s\n", oneLine(d.Summary), who)
		if d.RootCause != "" {
			fmt.Printf("      root cause: %s\n", oneLine(d.RootCause))
		}
	}

	// ── 4. Plan ───────────────────────────────────────────────────────────
	step(4, "Compiling a typed remediation plan")
	dep, err := typed.AppsV1().Deployments(ns).Get(ctx, demoDeployment, metav1.GetOptions{})
	if err != nil {
		return err
	}
	plan, ok := remediation.ProbePortMismatch(dep)
	if !ok {
		return errors.New("no remediation strategy matched — the demo workload is not in the expected state")
	}
	printPlan(plan)

	// ── 5. Gate ───────────────────────────────────────────────────────────
	step(5, "Approval gate (autonomy: assisted)")
	if !yes && !confirm("   Apply this plan?") {
		fmt.Println("   ✋ Not approved — nothing was changed.")
		return nil
	}
	fmt.Println("   ✅ approved")

	// ── 6. Act ────────────────────────────────────────────────────────────
	step(6, "Applying with ephemeral, least-privilege credentials")
	creds, err := sandbox.MintScoped(ctx, typed, clients.Config, ns, planRBAC(plan), 10*time.Minute)
	if err != nil {
		return fmt.Errorf("mint scoped credentials: %w", err)
	}
	defer func() {
		cctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if rerr := creds.Revoke(cctx); rerr == nil {
			fmt.Printf("   🔑 ServiceAccount %s revoked\n", creds.ServiceAccount)
		}
	}()
	fmt.Printf("   🔑 ServiceAccount %s — may only %s deployments/%s (token expires %s)\n",
		creds.ServiceAccount, strings.Join(plan.Actions[0].RBAC.Verbs, "+"), demoDeployment, creds.ExpiresAt.Local().Format("15:04:05"))
	scopedDyn, err := dynamic.NewForConfig(creds.Config)
	if err != nil {
		return err
	}
	if sandbox.Available(ctx, clients.Dynamic) {
		fmt.Println("   🔒 Agent Sandbox is installed; this demo applies from the CLI with the scoped token (in-sandbox executor: see ROADMAP.md)")
	}
	for _, a := range plan.Actions {
		if err := remediation.Apply(ctx, scopedDyn, a); err != nil {
			return fmt.Errorf("apply %s: %w", a.Type, err)
		}
		fmt.Printf("   ✏️  %s\n", a.Explain)
	}
	if err := proveScoped(ctx, scopedDyn, ns); err != nil {
		return err
	}

	// ── 7. Verify ─────────────────────────────────────────────────────────
	step(7, "Verifying: rollout complete and pods stable for 30s")
	timeout := time.Duration(plan.Verify.TimeoutSeconds) * time.Second
	if verr := remediation.WaitRolloutHealthy(ctx, typed, ns, demoDeployment, timeout, 30*time.Second); verr != nil {
		fmt.Printf("   ❌ verify failed: %v\n   ↩️  rolling back\n", verr)
		for i := len(plan.Actions) - 1; i >= 0; i-- {
			if rerr := remediation.Apply(context.Background(), scopedDyn, *plan.Actions[i].Rollback); rerr != nil {
				return fmt.Errorf("verify failed (%v) and rollback failed: %w", verr, rerr)
			}
		}
		return fmt.Errorf("remediation rolled back: %w", verr)
	}
	fmt.Println("   ✅ deployment healthy, no restarts")

	// ── 8. Re-scan ────────────────────────────────────────────────────────
	step(8, "Re-scanning the namespace")
	findings, _ := analyzer.DefaultRegistry().Run(ctx, typed, scope)
	if live := liveFindings(ctx, typed, ns, findings); len(live) > 0 {
		for _, f := range live {
			fmt.Printf("   %s %s  %s\n", severityIcon(f.Severity), f.Reason, f.Resource)
		}
	} else {
		fmt.Println("   ✅ no problems detected")
	}

	fmt.Println("\n🦖 Fixed: detected, diagnosed, planned, approved, applied with least privilege, verified.")
	return nil
}

func step(n int, title string) { fmt.Printf("\n[%d/8] %s\n", n, title) }

func createDemoNamespace(ctx context.Context, clients *kube.Clients, ns string) error {
	existing, err := clients.Typed.CoreV1().Namespaces().Get(ctx, ns, metav1.GetOptions{})
	switch {
	case err == nil && existing.Labels[demoLabel] != "true":
		return fmt.Errorf("namespace %q already exists and was not created by kz demo — pick another with --demo-namespace", ns)
	case err == nil:
		return fmt.Errorf("namespace %q is left over from an earlier demo — delete it first: kubectl delete namespace %s", ns, ns)
	case !apierrors.IsNotFound(err):
		return fmt.Errorf("check namespace: %w", err)
	}
	_, err = clients.Typed.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
		Name:   ns,
		Labels: map[string]string{demoLabel: "true", "app.kubernetes.io/managed-by": "kubezilla"},
	}}, metav1.CreateOptions{})
	if err != nil {
		return fmt.Errorf("create namespace: %w", err)
	}
	fmt.Printf("   namespace %s created\n", ns)
	return nil
}

// brokenCheckout mirrors config/samples/broken-checkout.yaml: the container
// listens on :3000 but the liveness probe checks :8080.
func brokenCheckout(ns string) *appsv1.Deployment {
	labels := map[string]string{"app": demoDeployment}
	replicas := int32(1)
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: demoDeployment, Namespace: ns, Labels: labels},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Selector: &metav1.LabelSelector{MatchLabels: labels},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec: corev1.PodSpec{Containers: []corev1.Container{{
					Name:  demoDeployment,
					Image: "hashicorp/http-echo:1.0",
					Args:  []string{"-listen=:3000", "-text=checkout ok"},
					Ports: []corev1.ContainerPort{{ContainerPort: 3000}},
					LivenessProbe: &corev1.Probe{
						ProbeHandler: corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{
							Path: "/", Port: intstr.FromInt32(8080), // BUG: app listens on 3000
						}},
						InitialDelaySeconds: 5, PeriodSeconds: 5, FailureThreshold: 2,
					},
				}}},
			},
		},
	}
}

// waitForCrashLoop polls the read-only analyzers until they report the demo
// pod in CrashLoopBackOff.
func waitForCrashLoop(ctx context.Context, client kubernetesInterface, scope analyzer.Scope, timeout time.Duration) (*analyzer.Finding, error) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		findings, _ := (analyzer.PodAnalyzer{}).Analyze(ctx, client, scope)
		for i := range findings {
			if findings[i].Reason == "CrashLoopBackOff" {
				return &findings[i], nil
			}
		}
		fmt.Print(".")
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(3 * time.Second):
		}
	}
	return nil, fmt.Errorf("the demo pod did not reach CrashLoopBackOff within %s (is the image pullable? kubectl -n %s get pods)", timeout, scope.Namespace)
}

func printPlan(p *remediation.Plan) {
	fmt.Printf("   📋 %s\n", p.Summary)
	fmt.Printf("      root cause: %s\n", p.RootCause)
	fmt.Printf("      risk: %s · confidence: %.0f%% · verify: %s (≤%ds)\n", p.Risk, p.Confidence*100, p.Verify.Kind, p.Verify.TimeoutSeconds)
	for _, a := range p.Actions {
		fmt.Printf("      • %s %s/%s\n", a.Type, a.Target.Resource, a.Target.Name)
		fmt.Printf("        patch:    %s\n", a.Patch)
		fmt.Printf("        rollback: %s\n", a.Rollback.Patch)
		fmt.Printf("        rbac:     %s on %s %v\n", strings.Join(a.RBAC.Verbs, ","), a.RBAC.Resource, a.RBAC.ResourceNames)
	}
}

func planRBAC(p *remediation.Plan) []remediation.RBAC {
	var rules []remediation.RBAC
	for _, a := range p.Actions {
		rules = append(rules, a.RBAC)
	}
	return rules
}

// proveScoped shows that the scoped token really is scoped: it must not be
// able to read anything the plan did not ask for.
func proveScoped(ctx context.Context, dyn dynamic.Interface, ns string) error {
	gvr := podsGVR
	_, err := dyn.Resource(gvr).Namespace(ns).List(ctx, metav1.ListOptions{Limit: 1})
	switch {
	case apierrors.IsForbidden(err):
		fmt.Println("   🛡️  same token tried to list pods → Forbidden (least privilege holds)")
		return nil
	case err == nil:
		return errors.New("scoped token could list pods — refusing to continue: RBAC is broader than the plan declared")
	default:
		return fmt.Errorf("least-privilege check: %w", err)
	}
}

// liveFindings drops findings about pods that are already gone (the old,
// crash-looping replica may linger in events for a while).
func liveFindings(ctx context.Context, client kubernetesInterface, ns string, findings []analyzer.Finding) []analyzer.Finding {
	var out []analyzer.Finding
	for _, f := range findings {
		if f.Resource.Kind == "Pod" {
			if _, err := client.CoreV1().Pods(ns).Get(ctx, f.Resource.Name, metav1.GetOptions{}); apierrors.IsNotFound(err) {
				continue
			}
		}
		out = append(out, f)
	}
	return out
}

func confirm(q string) bool {
	fmt.Printf("%s [y/N] ", q)
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true
	}
	return false
}

func isTerminal(f *os.File) bool {
	st, err := f.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}

func currentContext(kubeconfig string) string {
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	if kubeconfig != "" {
		rules.ExplicitPath = kubeconfig
	}
	raw, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, &clientcmd.ConfigOverrides{}).RawConfig()
	if err != nil || raw.CurrentContext == "" {
		return "in-cluster"
	}
	return raw.CurrentContext
}

func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 160 {
		s = s[:157] + "..."
	}
	return s
}

type kubernetesInterface = kubernetes.Interface

var podsGVR = schema.GroupVersionResource{Version: "v1", Resource: "pods"}
