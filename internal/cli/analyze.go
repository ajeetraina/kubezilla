package cli

import (
	"context"
	"fmt"

	"github.com/ajeetraina/kubezilla/internal/analyzer"

	"github.com/spf13/cobra"
)

func newAnalyzeCommand(gf *globalFlags) *cobra.Command {
	var verify bool
	cosign := &analyzer.CosignVerifier{}
	cmd := &cobra.Command{
		Use:   "analyze",
		Short: "Read-only scan of the cluster (no LLM required)",
		Long: "Runs KubeZilla's analyzers and prints findings. Never mutates anything and needs no API key.\n\n" +
			"--verify-signatures additionally checks every image's cosign signature (needs cosign on PATH and\n" +
			"network access to the registry and the Sigstore transparency log). Without --signature-key it accepts\n" +
			"any keyless signature matching --signature-identity / --signature-issuer (regular expressions).",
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

			var opts analyzer.Options
			if verify {
				v, err := analyzer.NewCosignVerifier()
				if err != nil {
					fmt.Printf("note: %v — skipping signature checks (install cosign: https://docs.sigstore.dev/cosign/system_config/installation/)\n\n", err)
				} else {
					v.Key, v.Identity, v.Issuer = cosign.Key, cosign.Identity, cosign.Issuer
					opts.Signatures = v
				}
			}

			findings, err := analyzer.NewDefaultRegistry(opts).Run(ctx, clients.Typed, gf.scope())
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
			fmt.Printf("\n%d finding(s). Run `kz diagnose` for AI root-cause analysis.\n", len(findings))
			return nil
		},
	}
	f := cmd.Flags()
	f.BoolVar(&verify, "verify-signatures", false, "verify image signatures with cosign (network; skipped if cosign is missing)")
	f.StringVar(&cosign.Key, "signature-key", "", "cosign public key path or KMS URI (default: keyless)")
	f.StringVar(&cosign.Identity, "signature-identity", "", "regexp for the keyless signer identity (default: any)")
	f.StringVar(&cosign.Issuer, "signature-issuer", "", "regexp for the keyless OIDC issuer (default: any)")
	return cmd
}
