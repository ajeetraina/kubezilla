package cli

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/ajeetraina/kubezilla/internal/audit"
	"github.com/ajeetraina/kubezilla/internal/dashboard"
	"github.com/ajeetraina/kubezilla/internal/kube"
	"github.com/ajeetraina/kubezilla/internal/llm"

	"github.com/spf13/cobra"
)

func newDashboardCommand(gf *globalFlags) *cobra.Command {
	var (
		addr          string
		enableActions bool
		readOnly      bool
		kubeContext   string
		inCluster     bool
		oidc          dashboard.OIDCConfig
		sessionKey    string
		policyFile    string
		auditFile     string
		trustDomain   string
		rates         = dashboard.DefaultCostRates
	)
	cmd := &cobra.Command{
		Use:   "dashboard",
		Short: "Open the KubeZilla control plane: manage, shell into and talk to your cluster",
		Long: `Serves the KubeZilla dashboard on your machine — a control plane for your
cluster in a single binary:

  • Manage: apply YAML (dry-run first), browse/edit/delete any resource kind,
    scale and restart workloads, create namespaces and Agent Sandboxes
  • Shell: an interactive terminal into any container
  • Talk to the pod: chat with an AI that sees the pod's spec, events and logs
  • Visualize: topology graph, CPU/memory (metrics-server), health
  • Sandboxes: create governed AI sandboxes on the cluster (Agent Sandbox)
    or as microVMs on this machine (Docker Sandboxes), shell into them, and
    see what each one costs
  • Governance: one policy file decides which models, actions, images and
    sandboxes are allowed; every decision lands in a hash-chained audit trail
  • Your model: Claude, OpenAI, Gemini, Hugging Face, or local runners
    (Ollama, Docker Model Runner, LM Studio, vLLM) — picked in Settings

It acts with your kubeconfig credentials, exactly like kubectl, and audits
every change. On localhost it can manage the cluster by default; pass
--read-only to turn changes off. On any other address, changes stay off unless
you pass --enable-actions. Switch clusters from the top bar: every context in
your kubeconfig is listed (the file itself is never modified).

For teams, run it in the cluster with sign-in (see the Helm chart's
dashboard.enabled): --in-cluster plus --oidc-issuer/--oidc-client-id/
--oidc-redirect-url. Each user signs in with OIDC (authorization code + PKCE)
and every request is made by impersonating them, so Kubernetes RBAC decides
what each person can see and change.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if oidc.ClientSecret == "" {
				oidc.ClientSecret = os.Getenv("KZ_OIDC_CLIENT_SECRET")
			}
			if sessionKey == "" {
				sessionKey = os.Getenv("KZ_SESSION_KEY")
			}
			login := oidc.Issuer != ""
			if inCluster && !login {
				return fmt.Errorf("--in-cluster needs --oidc-issuer, --oidc-client-id and --oidc-redirect-url: a shared dashboard must have sign-in")
			}

			var (
				clients *kube.Clients
				err     error
			)
			switch {
			case inCluster:
				clients, err = kube.NewInCluster()
			case kubeContext != "":
				clients, err = kube.NewForContext(gf.kubeconfig, kubeContext)
			default:
				clients, err = gf.clients()
			}
			if err != nil {
				return err
			}
			// The cluster picker lists the kubeconfig's contexts; it is off on a
			// shared (sign-in) dashboard, where one switch would move everyone.
			switchable := false
			if !inCluster && !login {
				if ctxs, current, lerr := kube.ListContexts(gf.kubeconfig); lerr == nil && len(ctxs) > 0 {
					switchable = true
					if kubeContext == "" {
						kubeContext = current
					}
				}
			}

			loopback := dashboard.IsLoopback(addr)
			if !cmd.Flags().Changed("enable-actions") {
				// With sign-in, Kubernetes RBAC gates each user's actions.
				enableActions = loopback || login
			}
			if readOnly {
				enableActions = false
			}
			policy, err := loadPolicy(policyFile)
			if err != nil {
				return err
			}
			trail, err := audit.Open(auditFile, 500)
			if err != nil {
				return err
			}
			opts := dashboard.Options{
				Addr:           addr,
				EnableActions:  enableActions,
				NewProvider:    func() (llm.Provider, error) { return gf.newProvider() },
				Kubeconfig:     gf.kubeconfig,
				Context:        kubeContext,
				SwitchContexts: switchable,
				Policy:         policy,
				Audit:          trail,
				Actor:          actor(gf.kubeconfig),
				TrustDomain:    trustDomain,
				CostRates:      &rates,
			}
			if login {
				oidc.SessionKey = []byte(sessionKey)
				opts.OIDC = &oidc
			}
			srv := dashboard.New(clients, opts)

			if login {
				fmt.Fprintf(os.Stderr, "sign-in: OIDC via %s; requests impersonate each signed-in user\n", oidc.Issuer)
			} else if !loopback {
				fmt.Fprintf(os.Stderr, "warning: %s is reachable from other machines and the dashboard has no login. "+
					"Anyone who can reach it acts with your Kubernetes credentials.\n", addr)
			}
			mode := "read-only"
			if enableActions {
				mode = "manage mode — changes act with your kubeconfig and are audited; --read-only to disable"
				if login {
					mode = "sign-in required — each user acts with their own RBAC, audited"
				}
			}
			fmt.Printf("🦖 KubeZilla dashboard (%s) → http://%s\n", mode, addr)
			fmt.Printf("   policy: %s (%s) · audit: %s\n   Ctrl+C to stop.\n", firstNonEmpty(policy.Metadata.Name, "unnamed"), policy.Source, firstNonEmpty(trail.Path(), "in memory only"))

			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			return srv.ListenAndServe(ctx)
		},
	}
	cmd.Flags().StringVar(&addr, "addr", "127.0.0.1:7878", "address to listen on")
	cmd.Flags().BoolVar(&enableActions, "enable-actions", false, "allow changes from the dashboard (default: on for localhost, off otherwise); each one is audited")
	cmd.Flags().BoolVar(&readOnly, "read-only", false, "view only: disable every change, shell and apply")
	cmd.Flags().StringVar(&kubeContext, "context", "", "kubeconfig context to start on (default: the current context)")
	cmd.Flags().BoolVar(&inCluster, "in-cluster", false, "run inside the cluster with the pod's service account; requires OIDC sign-in")
	cmd.Flags().StringVar(&oidc.Issuer, "oidc-issuer", "", "OIDC issuer URL; turns on sign-in and per-user impersonation")
	cmd.Flags().StringVar(&oidc.ClientID, "oidc-client-id", "", "OIDC client ID")
	cmd.Flags().StringVar(&oidc.ClientSecret, "oidc-client-secret", "", "OIDC client secret (or $KZ_OIDC_CLIENT_SECRET; empty for a public PKCE client)")
	cmd.Flags().StringVar(&oidc.RedirectURL, "oidc-redirect-url", "", "OIDC redirect URL, e.g. https://kubezilla.example.com/auth/callback")
	cmd.Flags().StringVar(&oidc.UsernameClaim, "oidc-username-claim", "email", "ID-token claim used as the Kubernetes user name")
	cmd.Flags().StringVar(&oidc.GroupsClaim, "oidc-groups-claim", "groups", "ID-token claim holding the user's groups")
	cmd.Flags().StringVar(&oidc.UsernamePrefix, "oidc-username-prefix", "", "prefix added to user names before impersonation (e.g. oidc:)")
	cmd.Flags().StringVar(&oidc.GroupsPrefix, "oidc-groups-prefix", "", "prefix added to each group before impersonation (e.g. oidc:)")
	cmd.Flags().StringSliceVar(&oidc.Scopes, "oidc-scopes", nil, "scopes to request besides openid (default: email,profile,groups)")
	cmd.Flags().DurationVar(&oidc.SessionTTL, "session-ttl", 8*time.Hour, "how long a sign-in lasts")
	cmd.Flags().StringVar(&sessionKey, "session-key", "", "key that encrypts session cookies (or $KZ_SESSION_KEY; generated if unset — replicas must share one)")
	cmd.Flags().StringVar(&policyFile, "policy", "", "governance policy file (see: kz policy init); default: built-in policy")
	cmd.Flags().StringVar(&auditFile, "audit-file", audit.DefaultPath(), "hash-chained audit trail file (\"\" keeps it in memory)")
	cmd.Flags().StringVar(&trustDomain, "trust-domain", "cluster.local", "SPIFFE trust domain for the IDs of remediation identities")
	cmd.Flags().Float64Var(&rates.CPUHour, "cost-cpu-hour", rates.CPUHour, "price of one CPU core per hour, for sandbox cost estimates")
	cmd.Flags().Float64Var(&rates.MemGiBHour, "cost-gib-hour", rates.MemGiBHour, "price of 1 GiB of memory per hour")
	cmd.Flags().Float64Var(&rates.GPUHour, "cost-gpu-hour", rates.GPUHour, "price of one GPU per hour")
	return cmd
}
