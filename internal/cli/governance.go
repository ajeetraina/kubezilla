package cli

import (
	"context"
	"fmt"
	"os"
	"os/user"
	"strings"
	"time"

	"github.com/ajeetraina/kubezilla/internal/audit"
	"github.com/ajeetraina/kubezilla/internal/governance"

	"github.com/spf13/cobra"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/yaml"
)

// loadPolicy returns the policy at path, or the built-in default.
func loadPolicy(path string) (*governance.Policy, error) {
	if path == "" {
		return governance.Default(), nil
	}
	return governance.Load(path)
}

// actor names the person at the keyboard for the audit trail: the OS user
// and the kubeconfig context they act through.
func actor(kubeconfig string) string {
	name := "unknown"
	if u, err := user.Current(); err == nil && u.Username != "" {
		name = u.Username
	}
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	if kubeconfig != "" {
		rules.ExplicitPath = kubeconfig
	}
	if raw, err := rules.Load(); err == nil && raw.CurrentContext != "" {
		return name + "@" + raw.CurrentContext
	}
	return name
}

const examplePolicy = `# KubeZilla governance policy. Use it with: kz dashboard --policy policy.yaml
apiVersion: kubezilla.dev/v1alpha1
kind: Policy
metadata:
  name: team-default
models:
  # Only models on this machine or a private network may see cluster data.
  localOnly: false
  # allowedProviders: [anthropic, docker-model-runner, ollama]
actions:
  # Turn whole actions off: exec, apply, delete, scale, fix, sandbox.create
  deny: []
  # Limit Fix it to these strategies (empty = all).
  allowedStrategies: []
sandboxes:
  # Only these images (path patterns; "registry/*" covers everything below it).
  allowedImages:
    - "dhi.io/*"
    - "docker.io/library/*"
  requireDigest: false
  defaultTTL: 1h
  maxTTL: 8h
  maxCPU: "2"
  maxMemory: 4Gi
  # none = no traffic at all; web = DNS + HTTP(S) to the internet, nothing in the cluster.
  networkModes: [none, web]
  defaultNetwork: none
  # Refuse sandboxes that would share the node kernel (needs gVisor or Kata).
  requireKernelIsolation: false
  # allowedNamespaces: [sandboxes]
`

func newPolicyCommand(_ *globalFlags) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "policy",
		Short: "Write, check and show the governance policy for models, actions and sandboxes",
	}
	cmd.AddCommand(&cobra.Command{
		Use:   "init [file]",
		Short: "Write a commented starter policy (default policy.yaml)",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			file := "policy.yaml"
			if len(args) == 1 {
				file = args[0]
			}
			if _, err := os.Stat(file); err == nil {
				return fmt.Errorf("%s already exists", file)
			}
			if err := os.WriteFile(file, []byte(examplePolicy), 0o644); err != nil {
				return err
			}
			fmt.Printf("Wrote %s. Check it with: kz policy check %s\n", file, file)
			return nil
		},
	})
	cmd.AddCommand(&cobra.Command{
		Use:   "check FILE",
		Short: "Validate a policy file",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			p, err := governance.Load(args[0])
			if err != nil {
				return err
			}
			fmt.Printf("✅ %s is a valid policy (%s)\n", args[0], firstNonEmpty(p.Metadata.Name, "unnamed"))
			return nil
		},
	})
	cmd.AddCommand(&cobra.Command{
		Use:   "show [FILE]",
		Short: "Print the effective policy (the built-in default without a file)",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			path := ""
			if len(args) == 1 {
				path = args[0]
			}
			p, err := loadPolicy(path)
			if err != nil {
				return err
			}
			b, err := yaml.Marshal(p)
			if err != nil {
				return err
			}
			fmt.Print(string(b))
			return nil
		},
	})
	return cmd
}

func newAuditCommand(_ *globalFlags) *cobra.Command {
	var file string
	cmd := &cobra.Command{
		Use:   "audit",
		Short: "Verify and export the tamper-evident audit trail",
		Long: `Every change made through KubeZilla is sealed into a hash chain: each entry
carries the SHA-256 of the one before it. Editing, removing or reordering any
entry breaks the chain, and verify points at the line.`,
	}
	cmd.PersistentFlags().StringVar(&file, "file", audit.DefaultPath(), "audit trail file")

	cmd.AddCommand(&cobra.Command{
		Use:   "verify",
		Short: "Check that no entry was changed, removed or reordered",
		RunE: func(_ *cobra.Command, _ []string) error {
			f, err := os.Open(file)
			if err != nil {
				return err
			}
			defer f.Close()
			res, err := audit.Verify(f, nil)
			if err != nil {
				return fmt.Errorf("❌ %s: %w", file, err)
			}
			fmt.Printf("✅ %s: %d entries, chain intact (head %s)\n", file, res.Entries, short(res.LastHash))
			return nil
		},
	})

	var format, endpoint string
	var headers []string
	export := &cobra.Command{
		Use:   "export",
		Short: "Print the trail as JSONL, CloudEvents or OTLP logs, or send it to a collector",
		Example: `  kz audit export --format cloudevents > audit.jsonl
  kz audit export --format otlp --endpoint http://otel-collector:4318/v1/logs
  kz audit export --format cloudevents --endpoint https://siem.example.com/ingest --header "Authorization=Bearer $TOKEN"`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			f, err := os.Open(file)
			if err != nil {
				return err
			}
			defer f.Close()
			entries, err := audit.ReadAll(f)
			if err != nil {
				return fmt.Errorf("refusing to export a broken chain: %w", err)
			}
			if endpoint == "" {
				return audit.Write(cmd.OutOrStdout(), format, entries)
			}
			h := map[string]string{}
			for _, kv := range headers {
				k, v, ok := strings.Cut(kv, "=")
				if !ok {
					return fmt.Errorf("--header %q: want Name=value", kv)
				}
				h[k] = v
			}
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			if err := audit.Send(ctx, nil, endpoint, format, h, entries); err != nil {
				return err
			}
			fmt.Fprintf(os.Stderr, "sent %d entries to %s as %s\n", len(entries), endpoint, format)
			return nil
		},
	}
	export.Flags().StringVar(&format, "format", audit.FormatJSONL, "jsonl | cloudevents | otlp")
	export.Flags().StringVar(&endpoint, "endpoint", "", "POST to this URL instead of printing (otlp or cloudevents)")
	export.Flags().StringArrayVar(&headers, "header", nil, "extra request header Name=value (repeatable)")
	cmd.AddCommand(export)
	return cmd
}

func short(h string) string {
	if len(h) > 12 {
		return h[:12]
	}
	return h
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}
