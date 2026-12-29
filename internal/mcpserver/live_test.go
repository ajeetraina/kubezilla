package mcpserver

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestLiveStdio drives a real `kz mcp` over stdio against the current
// kubeconfig context. It is opt-in:
//
//	KUBEZILLA_LIVE_MCP_NAMESPACE=kz-mcp-test go test -run TestLiveStdio -v ./internal/mcpserver/
//
// The namespace must hold a Deployment named by KUBEZILLA_LIVE_MCP_DEPLOYMENT
// (default "web") stuck on an image that cannot be pulled. The test prints the
// plan ID; apply it with `kz fix apply <id>`.
func TestLiveStdio(t *testing.T) {
	ns := os.Getenv("KUBEZILLA_LIVE_MCP_NAMESPACE")
	if ns == "" {
		t.Skip("set KUBEZILLA_LIVE_MCP_NAMESPACE to run against a live cluster")
	}
	dep := os.Getenv("KUBEZILLA_LIVE_MCP_DEPLOYMENT")
	if dep == "" {
		dep = "web"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	cmd := exec.Command("go", "run", "../../cmd/kz", "mcp")
	cmd.Stderr = os.Stderr
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "live-test", Version: "v0"}, nil).
		Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cs.Close() }()

	call := func(tool string, args map[string]any, out any) {
		t.Helper()
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil {
			t.Fatalf("%s: %v", tool, err)
		}
		if res.IsError {
			t.Fatalf("%s: tool error: %+v", tool, res.Content)
		}
		b, _ := json.Marshal(res.StructuredContent)
		if err := json.Unmarshal(b, out); err != nil {
			t.Fatal(err)
		}
	}

	var findings ListFindingsOutput
	call("list_findings", map[string]any{"namespace": ns}, &findings)
	t.Logf("list_findings: %d finding(s)", findings.Count)
	for _, f := range findings.Findings {
		t.Logf("  %s %s %s", f.Severity, f.Reason, f.Resource)
	}
	if findings.Count == 0 {
		t.Fatal("want at least one finding in the broken namespace")
	}

	var fix ProposeFixOutput
	call("propose_fix", map[string]any{"kind": "Deployment", "namespace": ns, "name": dep}, &fix)
	if !fix.Proposed {
		t.Fatalf("no plan proposed: %s", fix.Reason)
	}
	t.Logf("propose_fix: strategy=%s risk=%s plan=%s", fix.Strategy, fix.Risk, fix.PlanID)
	t.Logf("  %s", fix.Summary)
	t.Logf("APPLY WITH: %s", fix.ApplyCommand)
}
