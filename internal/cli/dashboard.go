package cli

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/ajeetraina/kubezilla/internal/dashboard"
	"github.com/ajeetraina/kubezilla/internal/llm"

	"github.com/spf13/cobra"
)

func newDashboardCommand(gf *globalFlags) *cobra.Command {
	var (
		addr          string
		enableActions bool
		readOnly      bool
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
  • Your model: Claude, OpenAI, Gemini, Hugging Face, or local runners
    (Ollama, Docker Model Runner, LM Studio, vLLM) — picked in Settings

It acts with your kubeconfig credentials, exactly like kubectl, and audits
every change. On localhost it can manage the cluster by default; pass
--read-only to turn changes off. On any other address, changes stay off unless
you pass --enable-actions.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			clients, err := gf.clients()
			if err != nil {
				return err
			}
			loopback := dashboard.IsLoopback(addr)
			if !cmd.Flags().Changed("enable-actions") {
				enableActions = loopback
			}
			if readOnly {
				enableActions = false
			}
			srv := dashboard.New(clients, dashboard.Options{
				Addr:          addr,
				EnableActions: enableActions,
				NewProvider:   func() (llm.Provider, error) { return gf.newProvider() },
			})

			if !loopback {
				fmt.Fprintf(os.Stderr, "warning: %s is reachable from other machines and the dashboard has no login. "+
					"Anyone who can reach it acts with your Kubernetes credentials.\n", addr)
			}
			mode := "read-only"
			if enableActions {
				mode = "manage mode — changes act with your kubeconfig and are audited; --read-only to disable"
			}
			fmt.Printf("🦖 KubeZilla dashboard (%s) → http://%s\n   Ctrl+C to stop.\n", mode, addr)

			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			return srv.ListenAndServe(ctx)
		},
	}
	cmd.Flags().StringVar(&addr, "addr", "127.0.0.1:7878", "address to listen on")
	cmd.Flags().BoolVar(&enableActions, "enable-actions", false, "allow changes from the dashboard (default: on for localhost, off otherwise); each one is audited")
	cmd.Flags().BoolVar(&readOnly, "read-only", false, "view only: disable every change, shell and apply")
	return cmd
}
