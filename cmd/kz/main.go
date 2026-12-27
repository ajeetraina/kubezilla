// Command kz is the KubeZilla CLI for the autonomous (and caged) Kubernetes SRE.
package main

import (
	"fmt"
	"os"

	"github.com/ajeetraina/kubezilla/internal/cli"
)

func main() {
	if err := cli.NewRootCommand().Execute(); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}
