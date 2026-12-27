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
	)
	cmd := &cobra.Command{
		Use:   "dashboard",
		Short: "Open the KubeZilla dashboard: Pods and AI agents in one place",
		Long: `Serves the KubeZilla dashboard on your machine.

One view of your cluster's Pods and of the AI agents running in Agent
Sandboxes (gVisor, Kata or microVM isolation), plus KubeZilla's findings and
AI diagnosis. The dashboard uses your kubeconfig, like kubectl, and is
read-only unless you pass --enable-actions.`,
		RunE: func(_ *cobra.Command, _ []string) error {
			clients, err := gf.clients()
			if err != nil {
				return err
			}
			srv := dashboard.New(clients, dashboard.Options{
				Addr:          addr,
				EnableActions: enableActions,
				NewProvider:   func() (llm.Provider, error) { return gf.newProvider() },
			})

			if !dashboard.IsLoopback(addr) {
				fmt.Fprintf(os.Stderr, "warning: %s is reachable from other machines and the dashboard has no login. "+
					"Anyone who can reach it acts with your Kubernetes credentials.\n", addr)
			}
			mode := "read-only"
			if enableActions {
				mode = "actions enabled"
			}
			fmt.Printf("🦖 KubeZilla dashboard (%s) → http://%s\n   Ctrl+C to stop.\n", mode, addr)

			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			return srv.ListenAndServe(ctx)
		},
	}
	cmd.Flags().StringVar(&addr, "addr", "127.0.0.1:7878", "address to listen on")
	cmd.Flags().BoolVar(&enableActions, "enable-actions", false, "allow changes from the dashboard (e.g. deleting a pod); each one is audited")
	return cmd
}
