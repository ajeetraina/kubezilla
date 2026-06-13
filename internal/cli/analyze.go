package cli

import (
	"context"
	"fmt"

	"github.com/ajeetraina/kubezilla/internal/analyzer"

	"github.com/spf13/cobra"
)

func newAnalyzeCommand(gf *globalFlags) *cobra.Command {
	return &cobra.Command{
		Use:   "analyze",
		Short: "Read-only scan of the cluster (like k8sgpt, no LLM required)",
		Long:  "Runs KubeZilla's analyzers and prints findings. Never mutates anything and needs no API key.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := context.Background()
			clients, err := gf.clients()
			if err != nil {
				return err
			}

			scopeMsg := "all namespaces"
			if gf.namespace != "" {
				scopeMsg = "namespace " + gf.namespace
			}
			fmt.Printf("🦖 KubeZilla — scanning %s\n\n", scopeMsg)

			findings, err := analyzer.DefaultRegistry().Run(ctx, clients.Typed, gf.scope())
			if err != nil {
				fmt.Printf("warning: some analyzers reported errors: %v\n\n", err)
			}

			if len(findings) == 0 {
				fmt.Println("✅ No problems detected. Cluster looks healthy in scope.")
				return nil
			}

			for _, f := range findings {
				fmt.Printf("  %s %s  %s\n", severityIcon(f.Severity), f.Reason, f.Resource.String())
				if f.Message != "" {
					fmt.Printf("     └─ %s\n", f.Message)
				}
			}
			fmt.Printf("\n%d finding(s). Run `kubezilla diagnose` for AI root-cause analysis.\n", len(findings))
			return nil
		},
	}
}
