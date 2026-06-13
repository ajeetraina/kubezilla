package cli

import (
	"context"
	"fmt"

	"github.com/ajeetraina/kubezilla/internal/agent"

	"github.com/spf13/cobra"
)

func newDiagnoseCommand(gf *globalFlags) *cobra.Command {
	return &cobra.Command{
		Use:   "diagnose",
		Short: "AI-powered root-cause analysis (observe + reason)",
		Long:  "Scans the cluster and asks the configured LLM (Claude by default) for the most likely root cause. Read-only.",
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

			fmt.Printf("🦖 KubeZilla — diagnosing (model: %s)\n\n", provider.Name())

			d, err := agent.New(clients.Typed, provider).Diagnose(ctx, gf.scope())
			if err != nil {
				return err
			}

			if len(d.Findings) == 0 {
				fmt.Println("✅ " + d.Summary)
				return nil
			}

			fmt.Printf("Findings: %d\n\n", len(d.Findings))
			for _, f := range d.Findings {
				fmt.Printf("  %s %s  %s\n", severityIcon(f.Severity), f.Reason, f.Resource.String())
			}

			fmt.Printf("\n🧠 Diagnosis\n")
			fmt.Printf("  Summary:    %s\n", d.Summary)
			if d.RootCause != "" {
				fmt.Printf("  Root cause: %s\n", d.RootCause)
				fmt.Printf("  Confidence: %.0f%%\n", d.Confidence*100)
			}
			fmt.Printf("\nRun `kubezilla agent run` to let KubeZilla propose and apply a sandboxed fix.\n")
			return nil
		},
	}
}
