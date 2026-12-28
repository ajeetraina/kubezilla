package cli

import (
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/ajeetraina/kubezilla/internal/llm"
	"github.com/ajeetraina/kubezilla/internal/mcpserver"
	"github.com/ajeetraina/kubezilla/internal/planstore"

	"github.com/spf13/cobra"
)

func newMCPCommand(gf *globalFlags) *cobra.Command {
	var httpAddr, auditPath string
	var allowRemote bool
	cmd := &cobra.Command{
		Use:   "mcp",
		Short: "Serve KubeZilla to AI agents over MCP (read + propose, a human applies)",
		Long: `Runs a Model Context Protocol server so Claude Desktop, Cursor, VS Code or
any MCP client can use your cluster through KubeZilla's guard rails instead of
a raw kubeconfig.

Tools: list_findings, diagnose, pod_logs, list_sandboxes, propose_fix.

None of them changes the cluster. propose_fix returns a typed plan and a plan
ID; a human reviews and applies it with:

  kz fix apply <plan-id>

Every tool call is appended to an audit log (JSON lines). By default the server
speaks stdio; --http serves streamable HTTP on a loopback address.`,
		Example: `  # Claude Desktop / Cursor / VS Code: "command": "kz", "args": ["mcp"]
  kz mcp
  kz mcp --http 127.0.0.1:7979`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			clients, err := gf.clients()
			if err != nil {
				return err
			}
			plans, err := planstore.Open("")
			if err != nil {
				return err
			}
			audit, err := mcpserver.NewAuditor(auditPath)
			if err != nil {
				return err
			}
			srv := mcpserver.New(mcpserver.Deps{
				Typed:       clients.Typed,
				Dynamic:     clients.Dynamic,
				NewProvider: func() (llm.Provider, error) { return gf.newProvider() },
				Plans:       plans,
				Audit:       audit,
			})

			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()

			// stdout belongs to the protocol in stdio mode: status goes to stderr.
			if httpAddr == "" {
				fmt.Fprintf(os.Stderr, "🦖 KubeZilla MCP server on stdio (audit: %s)\n", audit.Path())
				return mcpserver.ServeStdio(ctx, srv)
			}
			if !mcpserver.IsLoopback(httpAddr) && !allowRemote {
				return fmt.Errorf("%s is not a loopback address: the MCP server has no login, so pass --allow-remote only if the network is trusted", httpAddr)
			}
			if !mcpserver.IsLoopback(httpAddr) {
				fmt.Fprintf(os.Stderr, "warning: %s is reachable from other machines and the MCP server has no login. "+
					"Anyone who can reach it reads the cluster with your Kubernetes credentials.\n", httpAddr)
			}
			fmt.Fprintf(os.Stderr, "🦖 KubeZilla MCP server → http://%s (streamable HTTP, audit: %s)\n   Ctrl+C to stop.\n", httpAddr, audit.Path())
			return mcpserver.ServeHTTP(ctx, srv, httpAddr, allowRemote)
		},
	}
	cmd.Flags().StringVar(&httpAddr, "http", "", "serve streamable HTTP on this address (e.g. 127.0.0.1:7979) instead of stdio")
	cmd.Flags().BoolVar(&allowRemote, "allow-remote", false, "allow --http on a non-loopback address (no login: trusted networks only)")
	cmd.Flags().StringVar(&auditPath, "audit-log", "", "audit log path (default: <user config dir>/kubezilla/mcp-audit.jsonl)")
	return cmd
}
