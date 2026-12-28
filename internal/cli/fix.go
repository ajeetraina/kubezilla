package cli

import (
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/ajeetraina/kubezilla/internal/mcpserver"
	"github.com/ajeetraina/kubezilla/internal/planstore"
	"github.com/ajeetraina/kubezilla/internal/sandbox"

	"github.com/spf13/cobra"
)

func newFixCommand(gf *globalFlags) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "fix",
		Short: "Review and apply fix plans proposed by an agent (kz mcp → propose_fix)",
	}
	cmd.AddCommand(newFixListCommand(), newFixApplyCommand(gf))
	return cmd
}

func newFixListCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List pending fix plans",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			store, err := planstore.Open("")
			if err != nil {
				return err
			}
			recs, err := store.List()
			if err != nil {
				return err
			}
			if len(recs) == 0 {
				fmt.Println("No pending fix plans. An agent proposes one with the propose_fix tool of `kz mcp`.")
				return nil
			}
			for _, r := range recs {
				fmt.Printf("  %s  %-22s %s/%s  risk=%s  expires %s\n     %s\n", r.ID, r.Strategy, r.Namespace, r.Deployment,
					r.Plan.Risk, r.ExpiresAt.Local().Format("15:04:05"), r.Plan.Summary)
			}
			fmt.Println("\nReview and apply one with: kz fix apply <id>")
			return nil
		},
	}
}

func newFixApplyCommand(gf *globalFlags) *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:   "apply <plan-id>",
		Short: "Review a proposed plan and apply it with a short-lived, least-privilege identity",
		Long: `Shows the typed plan an agent proposed, asks for approval, then applies it the
same way kz demo does: a throwaway ServiceAccount that may only perform the
plan's actions, a check that it can do nothing else, verify, automatic
rollback on failure, and revoke. A plan can be applied once, within 30
minutes of being proposed.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !yes && !isTerminal(os.Stdin) {
				return errors.New("stdin is not a terminal: pass --yes to approve the plan non-interactively")
			}
			store, err := planstore.Open("")
			if err != nil {
				return err
			}
			id := args[0]
			rec, err := store.Get(id)
			if err != nil {
				return err
			}
			fmt.Printf("🦖 KubeZilla — fix plan %s (proposed via %s at %s)\n", rec.ID, rec.Source, rec.Created.Local().Format("15:04:05"))
			fmt.Printf("   cluster context: %s · deployment %s/%s · strategy: %s\n", currentContext(gf.kubeconfig), rec.Namespace, rec.Deployment, rec.Strategy)
			printPlan(rec.Plan)
			if !yes && !confirm("   Apply this plan?") {
				fmt.Println("   ✋ Not approved — nothing was changed. The plan stays pending until it expires.")
				return nil
			}
			// Claim after approval: the plan leaves the store and cannot be applied twice.
			rec, err = store.Claim(id)
			if err != nil {
				return err
			}
			fmt.Println("   ✅ approved")

			clients, err := gf.clients()
			if err != nil {
				return err
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			fmt.Println("\nApplying with ephemeral, least-privilege credentials")
			start := time.Now()
			outcome, runErr := sandbox.Run(ctx, clients, rec.Plan, sandbox.RunOptions{}, printRunEvent)

			entry := mcpserver.AuditEntry{Tool: "kz fix apply", PlanID: rec.ID, Status: string(outcome),
				Args:       map[string]any{"strategy": rec.Strategy, "namespace": rec.Namespace, "deployment": rec.Deployment},
				DurationMS: time.Since(start).Milliseconds()}
			if runErr != nil {
				entry.Error = runErr.Error()
			}
			if audit, aerr := mcpserver.NewAuditor(""); aerr == nil {
				if aerr := audit.Record(entry); aerr != nil {
					fmt.Fprintf(os.Stderr, "warning: audit log: %v\n", aerr)
				}
			}
			if outcome != sandbox.OutcomeVerified {
				return fmt.Errorf("remediation %s: %w", outcome, runErr)
			}
			fmt.Printf("\n🦖 Fixed: %s/%s applied with least privilege and verified.\n", rec.Namespace, rec.Deployment)
			return nil
		},
	}
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "approve the plan without prompting")
	return cmd
}
