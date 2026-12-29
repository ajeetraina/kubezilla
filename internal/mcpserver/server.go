// Package mcpserver exposes KubeZilla to any MCP client (Claude Desktop,
// Cursor, VS Code, ...) through KubeZilla's guard rails instead of a raw
// kubeconfig: the agent can read findings, diagnoses, logs and sandboxes, and
// can propose a typed fix, but nothing it calls changes the cluster. A
// proposed plan is applied only when a human runs `kz fix apply <id>`.
//
// Every call passes a Guard (governance hook) and is appended to an audit log.
package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/ajeetraina/kubezilla/internal/llm"
	"github.com/ajeetraina/kubezilla/internal/planstore"
	"github.com/ajeetraina/kubezilla/internal/version"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
)

// Deps is everything the tools need. Tests pass fake clients.
type Deps struct {
	Typed   kubernetes.Interface
	Dynamic dynamic.Interface
	// NewProvider builds the LLM provider for diagnose. It is called per
	// request, so a missing API key only affects diagnose, not the server.
	NewProvider func() (llm.Provider, error)
	Plans       *planstore.Store
	Audit       *Auditor // nil discards
	Guard       Guard    // nil means AllowAll
}

const instructions = `KubeZilla is an AI SRE for Kubernetes. Use list_findings to see what is
broken, diagnose for a root cause, pod_logs for evidence, list_sandboxes for
Agent Sandbox status. propose_fix compiles a typed, reversible remediation plan
and returns a plan ID — it never changes the cluster. Only a human can apply a
plan, by running: kz fix apply <plan-id>. Tell the user that command; do not
claim the fix was applied.`

// New builds the MCP server with KubeZilla's tools registered.
func New(d Deps) *mcp.Server {
	if d.Guard == nil {
		d.Guard = AllowAll
	}
	s := mcp.NewServer(&mcp.Implementation{
		Name:    "kubezilla",
		Title:   "KubeZilla",
		Version: version.Version,
	}, &mcp.ServerOptions{Instructions: instructions})
	t := &tools{d: d}
	t.register(s)
	return s
}

// auditPlanID lets an output attach a plan ID to its audit entry.
type auditPlanID interface{ planID() string }

// addTool registers a handler wrapped with the guard and the audit log.
func addTool[In, Out any](s *mcp.Server, d *Deps, tool *mcp.Tool, h func(context.Context, In) (Out, error)) {
	mcp.AddTool(s, tool, func(ctx context.Context, _ *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
		start := time.Now()
		args := toArgs(in)
		entry := AuditEntry{Time: start.UTC(), Tool: tool.Name, Args: args}
		var zero Out
		if err := d.Guard.Allow(tool.Name, args); err != nil {
			entry.Status, entry.Error = "denied", err.Error()
			d.record(entry, start)
			return nil, zero, fmt.Errorf("refused by policy: %w", err)
		}
		out, err := h(ctx, in)
		if err != nil {
			entry.Status, entry.Error = "error", err.Error()
		} else {
			entry.Status = "ok"
			if p, ok := any(out).(auditPlanID); ok {
				entry.PlanID = p.planID()
			}
		}
		d.record(entry, start)
		return nil, out, err
	})
}

func (d *Deps) record(e AuditEntry, start time.Time) {
	e.DurationMS = time.Since(start).Milliseconds()
	if err := d.Audit.Record(e); err != nil {
		log.Printf("kz mcp: audit log: %v", err)
	}
}

func toArgs(in any) map[string]any {
	b, err := json.Marshal(in)
	if err != nil {
		return nil
	}
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	return m
}

// ServeStdio serves one client over stdin/stdout until it disconnects.
func ServeStdio(ctx context.Context, s *mcp.Server) error {
	return s.Run(ctx, &mcp.StdioTransport{})
}

// HTTPHandler returns the streamable HTTP handler, wrapped with Host and
// Origin checks: when bound to loopback, requests must name a loopback host
// (DNS-rebinding protection), and any browser Origin must match the Host.
func HTTPHandler(s *mcp.Server, loopback bool) http.Handler {
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s }, nil)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if loopback && !loopbackHost(r.Host) {
			http.Error(w, "forbidden host", http.StatusForbidden)
			return
		}
		if o := r.Header.Get("Origin"); o != "" && o != "http://"+r.Host && o != "https://"+r.Host {
			http.Error(w, "cross-origin request refused", http.StatusForbidden)
			return
		}
		h.ServeHTTP(w, r)
	})
}

// ServeHTTP serves streamable HTTP on addr until ctx is done. A non-loopback
// addr is refused unless allowRemote is set.
func ServeHTTP(ctx context.Context, s *mcp.Server, addr string, allowRemote bool) error {
	loopback := IsLoopback(addr)
	if !loopback && !allowRemote {
		return fmt.Errorf("%s is not a loopback address: the MCP server has no login, so pass --allow-remote only if the network is trusted", addr)
	}
	srv := &http.Server{Addr: addr, Handler: HTTPHandler(s, loopback), ReadHeaderTimeout: 10 * time.Second}
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := srv.Shutdown(sctx); err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	}
}

// IsLoopback reports whether addr (host:port) binds only to this machine.
func IsLoopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	return loopbackHost(host)
}

func loopbackHost(hostport string) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
