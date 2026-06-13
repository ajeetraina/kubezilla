// Package cli wires the cobra command tree for the kubezilla binary.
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

// NewRootCommand builds the root `kubezilla` command and its subcommands.
func NewRootCommand() *cobra.Command {
	gf := &globalFlags{}

	root := &cobra.Command{
		Use:   "kubezilla",
		Short: "KubeZilla 🦖 — the autonomous (and caged) Kubernetes SRE",
		Long: version.Banner + `
KubeZilla detects, diagnoses, plans and remediates Kubernetes problems
autonomously — running every action inside a kernel-isolated Agent Sandbox.

Start with:
  kubezilla analyze            # read-only scan (like k8sgpt)
  kubezilla diagnose -n ns     # AI root-cause analysis
  kubezilla agent run -n ns    # the full, sandboxed loop`,
		SilenceUsage:  true,
		SilenceErrors: true,
	}

	root.PersistentFlags().StringVar(&gf.kubeconfig, "kubeconfig", "", "path to kubeconfig (defaults to $KUBECONFIG or ~/.kube/config)")
	root.PersistentFlags().StringVarP(&gf.namespace, "namespace", "n", "", "namespace to scope to (default: all namespaces)")
	root.PersistentFlags().StringVar(&gf.model, "model", "", "LLM model id (default: $KUBEZILLA_MODEL or claude-opus-4-8)")
	root.PersistentFlags().StringVar(&gf.provider, "provider", "", "force LLM provider: anthropic|openai|gemini|ollama|mock")

	root.AddCommand(
		newVersionCommand(),
		newAnalyzeCommand(gf),
		newDiagnoseCommand(gf),
		newAgentCommand(gf),
		newDemoCommand(),
	)
	return root
}
