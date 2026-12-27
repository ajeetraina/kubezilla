package cli

import (
	"fmt"

	"github.com/ajeetraina/kubezilla/internal/version"

	"github.com/spf13/cobra"
)

func newVersionCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the KubeZilla version",
		RunE: func(_ *cobra.Command, _ []string) error {
			fmt.Printf("kz (KubeZilla) %s\n", version.Version)
			return nil
		},
	}
}
