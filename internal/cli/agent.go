package cli

import (
	"context"
	"fmt"

	"github.com/ajeetraina/kubezilla/internal/agent"
	"github.com/ajeetraina/kubezilla/internal/sandbox"

	"github.com/spf13/cobra"
)

func newAgentCommand(gf *globalFlags) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "agent",
		Short: "Run KubeZilla as an autonomous agent",
	}
	cmd.AddCommand(newAgentRunCommand(gf))
	return cmd
}

func newAgentRunCommand(gf *globalFlags) *cobra.Command {
	var autonomy string
	run := &cobra.Command{
		Use:   "run",
		Short: "Run the full loop: observe → reason → plan → gate → act (sandboxed) → verify",
		RunE: func(_ *cobra.Command, _ []string) error {
			ctx := context.Background()
			clients, err := gf.clients()
			if err != nil {
				return err
			}
			provider, err := gf.newProvider()
			if err != nil {
				return err
			}

			level := agent.Autonomy(autonomy)
			fmt.Printf("🦖 KubeZilla agent — autonomy: %s, model: %s\n\n", level, provider.Name())

			d, err := agent.New(clients.Typed, provider).Diagnose(ctx, gf.scope())
			if err != nil {
				return err
			}
			if len(d.Findings) == 0 {
				fmt.Println("✅ " + d.Summary)
				return nil
			}

			fmt.Printf("🧠 %s\n", d.Summary)
			if d.RootCause != "" {
				fmt.Printf("   root cause: %s (confidence %.0f%%)\n", d.RootCause, d.Confidence*100)
			}
			fmt.Println()

			// Report on the safety substrate the agent would act through.
			cfg := sandbox.DefaultConfig()
			if sandbox.Available(ctx, clients.Dynamic) {
				fmt.Printf("🔒 Agent Sandbox detected — remediation would run %s-isolated, scoped SA (TTL %ds).\n",
					cfg.Runtime, cfg.TTLSeconds)
			} else {
				fmt.Printf("⚠️  Agent Sandbox not installed — install https://agent-sandbox.sigs.k8s.io for kernel-isolated remediation.\n")
			}

			switch level {
			case agent.AutonomyObserve:
				fmt.Println("\nAutonomy 'observe': diagnosis only, no changes proposed.")
			default:
				fmt.Println("\nNext: KubeZilla compiles a typed RemediationPlan (with verify + rollback),")
				fmt.Println("gates it on policy + autonomy, then executes it inside the sandbox.")
				fmt.Printf("On '%s', it would prompt for approval before applying. (apply path: v0.2 — see ROADMAP.md)\n", level)
			}
			return nil
		},
	}
	run.Flags().StringVar(&autonomy, "autonomy", string(agent.AutonomyAssisted), "observe|assisted|auto-safe|autonomous")
	return run
}
