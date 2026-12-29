// Package cli wires the cobra command tree for the kz binary.
package cli

import (
	"github.com/ajeetraina/kubezilla/internal/version"

	"github.com/spf13/cobra"
)

// globalFlags are shared across subcommands.
type globalFlags struct {
	kubeconfig string
	namespace  string
	model      string
	provider   string
}

// NewRootCommand builds the root `kz` command and its subcommands.
func NewRootCommand() *cobra.Command {
	gf := &globalFlags{}

	root := &cobra.Command{
		Use:   "kz",
		Short: "KubeZilla 🦖 — the autonomous (and caged) Kubernetes SRE",
		Long: version.Banner + `
KubeZilla detects, diagnoses, plans and remediates Kubernetes problems
autonomously — running every action inside a kernel-isolated Agent Sandbox.

Start with:
  kz analyze            # read-only scan, no LLM needed
  kz diagnose -n ns     # AI root-cause analysis
  kz agent run -n ns    # the full, sandboxed loop
  kz aibom              # every model, agent and MCP server (AI-BOM)
  kz dashboard          # Pods + AI agents in one web UI
  kz mcp                # let IDE agents use the cluster, safely`,
		SilenceUsage:  true,
		SilenceErrors: true,
	}

	root.PersistentFlags().StringVar(&gf.kubeconfig, "kubeconfig", "", "path to kubeconfig (defaults to $KUBECONFIG or ~/.kube/config)")
	root.PersistentFlags().StringVarP(&gf.namespace, "namespace", "n", "", "namespace to scope to (default: all namespaces)")
	root.PersistentFlags().StringVar(&gf.model, "model", "", "LLM model id (default: $KUBEZILLA_MODEL or claude-opus-5-5)")
	root.PersistentFlags().StringVar(&gf.provider, "provider", "", "force LLM provider: anthropic|openai|gemini|ollama|mock")

	root.AddCommand(
		newVersionCommand(),
		newAnalyzeCommand(gf),
		newAIBOMCommand(gf),
		newDiagnoseCommand(gf),
		newAgentCommand(gf),
		newDashboardCommand(gf),
		newPolicyCommand(gf),
		newAuditCommand(gf),
		newDemoCommand(gf),
		newMCPCommand(gf),
		newFixCommand(gf),
	)
	return root
}
