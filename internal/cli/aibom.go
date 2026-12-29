package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/ajeetraina/kubezilla/internal/aibom"

	"github.com/spf13/cobra"
)

func newAIBOMCommand(gf *globalFlags) *cobra.Command {
	var (
		output        string
		allNamespaces bool
	)
	cmd := &cobra.Command{
		Use:   "aibom",
		Short: "Inventory every model, agent and MCP server in the cluster (AI-BOM)",
		Long: `Lists the AI running in the cluster: Agent Sandboxes, model servers (vLLM,
Ollama, TGI, llama.cpp, Triton, NVIDIA NIM, KServe, Ray Serve, ...), MCP
servers, workloads that call hosted LLM APIs, and GPU requests — each with the
evidence it was detected by.

Read-only. Hosted-LLM clients are found by env var and Secret NAMES; secret
values are never read. Export with -o cyclonedx for a CycloneDX 1.6 ML-BOM.`,
		Example: `  kz aibom                      # all namespaces, as a table
  kz aibom -n ml -o json
  kz aibom -o cyclonedx > aibom.cdx.json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			switch output {
			case "table", "json", "cyclonedx":
			default:
				return fmt.Errorf("unknown --output %q (want table, json or cyclonedx)", output)
			}
			clients, err := gf.clients()
			if err != nil {
				return err
			}
			ns := gf.namespace
			if allNamespaces {
				ns = ""
			}
			inv, err := aibom.Scan(context.Background(), clients, ns)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			switch output {
			case "json":
				return writeIndented(out, inv)
			case "cyclonedx":
				for _, e := range inv.Errors {
					fmt.Fprintln(os.Stderr, "warning:", e)
				}
				return writeIndented(out, inv.CycloneDX())
			}
			printInventory(out, inv)
			return nil
		},
	}
	cmd.Flags().StringVarP(&output, "output", "o", "table", "output format: table|json|cyclonedx")
	cmd.Flags().BoolVarP(&allNamespaces, "all-namespaces", "A", false, "scan all namespaces (overrides -n)")
	return cmd
}

func writeIndented(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func printInventory(w io.Writer, inv aibom.Inventory) {
	scope := "all namespaces"
	if inv.Namespace != "" {
		scope = "namespace " + inv.Namespace
	}
	fmt.Fprintf(w, "🦖 KubeZilla AI-BOM — %s\n\n", scope)
	for _, e := range inv.Errors {
		fmt.Fprintf(w, "warning: %s\n", e)
	}
	if len(inv.Errors) > 0 {
		fmt.Fprintln(w)
	}
	if len(inv.Items) == 0 {
		fmt.Fprintln(w, "No AI components found in scope.")
		return
	}

	for _, cat := range aibom.Categories {
		var items []aibom.Item
		for _, it := range inv.Items {
			if it.Category == cat {
				items = append(items, it)
			}
		}
		if len(items) == 0 {
			continue
		}
		fmt.Fprintf(w, "%s (%d)\n", cat.Title(), len(items))
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "  NAMESPACE\tNAME\tKIND\tFRAMEWORK / MODEL\tGPUS\tISOLATION\tLLM APIS\tDETECTED BY")
		for _, it := range items {
			fw := it.Framework
			if it.Model != "" {
				fw = strings.TrimSpace(fw + " · " + it.Model)
			}
			gpus := "-"
			if it.GPUs > 0 {
				gpus = strconv.FormatInt(it.GPUs, 10)
			}
			kind := it.Kind
			if it.Replicas > 1 {
				kind += fmt.Sprintf(" ×%d", it.Replicas)
			}
			why := ""
			if len(it.Evidence) > 0 {
				why = it.Evidence[0]
				if n := len(it.Evidence) - 1; n > 0 {
					why += fmt.Sprintf(" (+%d)", n)
				}
			}
			fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", it.Namespace, it.Name, kind, dash(fw), gpus, dash(it.Isolation), dash(strings.Join(it.Providers, ", ")), why)
		}
		_ = tw.Flush()
		fmt.Fprintln(w)
	}
	fmt.Fprintf(w, "%d component(s) · %d call hosted LLM APIs · %d GPU(s) requested. Use -o json for all evidence, -o cyclonedx to export.\n",
		len(inv.Items), inv.LLMClients, inv.GPUs)
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
