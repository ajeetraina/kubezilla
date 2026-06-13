package cli

import (
	"fmt"

	"github.com/spf13/cobra"
)

func newDemoCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "demo",
		Short: "Print steps to watch KubeZilla fix a broken workload in kind",
		RunE: func(_ *cobra.Command, _ []string) error {
			fmt.Print(`🦖 KubeZilla demo

This will (in a future release) create a deliberately-broken workload in a
local kind cluster and let KubeZilla fix it end-to-end, sandboxed.

For now, reproduce the classic CrashLoopBackOff demo manually:

  # 1. Create a kind cluster
  kind create cluster --name kubezilla-demo

  # 2. Deploy a workload with a misconfigured liveness probe (listens on 3000,
  #    probe hits 8080) — it will CrashLoopBackOff:
  kubectl apply -f https://raw.githubusercontent.com/ajeetraina/kubezilla/main/config/samples/broken-checkout.yaml

  # 3. Watch KubeZilla find it:
  kubezilla analyze -n default

  # 4. Get the AI root cause:
  kubezilla diagnose -n default

  # 5. Run the agent (assisted):
  kubezilla agent run -n default --autonomy assisted

See ROADMAP.md for the one-command "kubezilla demo" coming in v0.2.
`)
			return nil
		},
	}
}
