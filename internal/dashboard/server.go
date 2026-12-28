// Package dashboard serves the KubeZilla dashboard: one place to see and
// manage Pods and the AI agents running in Agent Sandboxes, plus KubeZilla's
// own findings and diagnoses.
//
// The UI is embedded in the binary, so `kz dashboard` needs nothing but a
// kubeconfig. It binds to loopback by default and acts with the caller's own
// Kubernetes credentials, exactly like kubectl.
package dashboard

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io/fs"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ajeetraina/kubezilla/internal/agent"
	"github.com/ajeetraina/kubezilla/internal/analyzer"
	"github.com/ajeetraina/kubezilla/internal/audit"
	"github.com/ajeetraina/kubezilla/internal/governance"
	"github.com/ajeetraina/kubezilla/internal/kube"
	"github.com/ajeetraina/kubezilla/internal/llm"
	"github.com/ajeetraina/kubezilla/internal/version"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

//go:embed ui
var uiFS embed.FS

// Options configures the dashboard server.
type Options struct {
	// Addr is the listen address, e.g. 127.0.0.1:7878.
	Addr string
	// EnableActions allows mutating operations (e.g. deleting a pod). Off by
	// default: the dashboard is read-only unless the operator opts in.
	EnableActions bool
	// NewProvider builds the LLM provider for "Diagnose with AI". It is called
	// lazily so the dashboard works without any API key.
	NewProvider func() (llm.Provider, error)
	// Kubeconfig is the kubeconfig path the CLI was started with ("" = the
	// default loading rules). It enables the cluster picker.
	Kubeconfig string
	// Context is the kubeconfig context the clients were built for ("" = the
	// kubeconfig's current-context).
	Context string
	// SwitchContexts allows switching kubeconfig contexts from the UI. Off in
	// in-cluster / OIDC mode, where one server is shared by many users.
	SwitchContexts bool
	// NewClients builds clients for a kubeconfig context (defaults to
	// kube.NewForContext); overridable in tests.
	NewClients func(kubeconfig, context string) (*kube.Clients, error)
	// OIDC turns on login and per-user impersonation (in-cluster mode).
	OIDC *OIDCConfig
	// Policy governs models, actions and sandboxes; nil means the built-in
	// default policy.
	Policy *governance.Policy
	// Audit is the hash-chained audit trail; nil keeps it in memory.
	Audit *audit.Log
	// Actor names the person running the dashboard, for the audit trail.
	Actor string
	// TrustDomain is used for SPIFFE IDs of remediation identities.
	TrustDomain string
	// CostRates prices sandbox resources; nil uses DefaultCostRates.
	CostRates *CostRates
}

// Server is the dashboard HTTP server.
type Server struct {
	cur   atomic.Pointer[cluster] // swapped as a whole when the context changes
	opts  Options
	audit *auditLog
	llm   *llmStore
	fixes *fixStore
	// forwards are the active port-forwards, closed on shutdown.
	forwards *forwardStore

	switchMu sync.Mutex // serialises context switches
	auth     *authenticator
	users    *userClients
	policy   *governance.Policy
	sbx      *sbxBackend
}

// New builds a Server.
func New(clients *kube.Clients, opts Options) *Server {
	if opts.Policy == nil {
		opts.Policy = governance.Default()
	}
	s := &Server{opts: opts, audit: newAuditLog(opts.Audit, opts.Actor), llm: newLLMStore(), fixes: newFixStore(),
		users: newUserClients(), forwards: newForwardStore(), policy: opts.Policy, sbx: newSbxBackend(IsLoopback(opts.Addr) && opts.OIDC == nil)}
	s.cur.Store(newCluster(clients, opts.Context))
	return s
}

// Handler returns the HTTP handler with all routes and safety middleware.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/config", s.handleConfig)
	mux.HandleFunc("GET /api/overview", s.handleOverview)
	mux.HandleFunc("GET /api/namespaces", s.handleNamespaces)
	mux.HandleFunc("GET /api/pods", s.handlePods)
	mux.HandleFunc("GET /api/pods/{namespace}/{name}/logs", s.handlePodLogs)
	mux.HandleFunc("POST /api/pods/{namespace}/{name}/delete", s.handlePodDelete)
	mux.HandleFunc("GET /api/agents", s.handleAgents)
	mux.HandleFunc("GET /api/aibom", s.handleAIBOM)
	mux.HandleFunc("GET /api/findings", s.handleFindings)
	mux.HandleFunc("POST /api/diagnose", s.handleDiagnose)
	mux.HandleFunc("GET /api/audit", s.handleAudit)
	mux.HandleFunc("GET /api/audit/export", s.handleAuditExport)
	mux.HandleFunc("GET /api/audit/verify", s.handleAuditVerify)
	mux.HandleFunc("GET /api/governance", s.handleGovernance)

	// Sandbox Studio: governed sandboxes on Kubernetes and Docker Sandboxes.
	mux.HandleFunc("GET /api/studio", s.handleStudio)
	mux.HandleFunc("POST /api/studio/sandboxes", s.handleStudioCreate)
	mux.HandleFunc("POST /api/studio/sandboxes/{namespace}/{name}/{op}", s.handleStudioOp)
	mux.HandleFunc("POST /api/studio/templates", s.handleStudioSaveTemplate)
	mux.HandleFunc("POST /api/studio/warmpools", s.handleStudioWarmPool)
	mux.HandleFunc("POST /api/studio/claims", s.handleStudioClaim)
	mux.HandleFunc("GET /api/studio/usage", s.handleStudioUsage)
	mux.HandleFunc("GET /api/sbx", s.handleSbxList)
	mux.HandleFunc("POST /api/sbx/sandboxes", s.handleSbxCreate)
	mux.HandleFunc("POST /api/sbx/sandboxes/{name}/{op}", s.handleSbxOp)
	mux.HandleFunc("GET /api/sbx/sandboxes/{name}/exec", s.handleSbxExec)
	mux.HandleFunc("GET /api/events", s.handleEvents)

	// Talk to the pod / the cluster, and a real shell.
	mux.HandleFunc("POST /api/pods/{namespace}/{name}/chat", s.handlePodChat)
	mux.HandleFunc("POST /api/chat", s.handleClusterChat)
	mux.HandleFunc("GET /api/pods/{namespace}/{name}/exec", s.handlePodExec)

	// Manage: apply YAML, any resource kind, workload actions.
	mux.HandleFunc("POST /api/apply", s.handleApply)
	mux.HandleFunc("GET /api/kinds", s.handleKinds)
	mux.HandleFunc("GET /api/resources", s.handleResources)
	mux.HandleFunc("GET /api/resource/yaml", s.handleResourceYAML)
	mux.HandleFunc("POST /api/resource/delete", s.handleResourceDelete)
	mux.HandleFunc("POST /api/workloads/{resource}/{namespace}/{name}/scale", s.handleScale)
	mux.HandleFunc("POST /api/workloads/{resource}/{namespace}/{name}/restart", s.handleRestart)
	mux.HandleFunc("POST /api/namespaces", s.handleNamespaceCreate)

	// Fix it: typed plan → approval → scoped apply → verify / auto-rollback.
	mux.HandleFunc("POST /api/fix/plan", s.handleFixPlan)
	mux.HandleFunc("POST /api/fix/{id}/apply", s.handleFixApply)
	mux.HandleFunc("GET /api/fix/{id}", s.handleFixStatus)

	// Visualize.
	mux.HandleFunc("GET /api/topology", s.handleTopology)
	mux.HandleFunc("GET /api/metrics", s.handleMetrics)

	// Bring your own model.
	mux.HandleFunc("GET /api/llm/presets", s.handleLLMPresets)
	mux.HandleFunc("GET /api/llm/settings", s.handleLLMSettingsGet)
	mux.HandleFunc("POST /api/llm/settings", s.handleLLMSettingsSet)
	mux.HandleFunc("POST /api/llm/test", s.handleLLMTest)
	mux.HandleFunc("POST /api/llm/models", s.handleLLMModels)

	// Port-forward, workload logs, Secret values.
	mux.HandleFunc("GET /api/portforward", s.handleForwardList)
	mux.HandleFunc("POST /api/portforward", s.handleForwardStart)
	mux.HandleFunc("DELETE /api/portforward/{id}", s.handleForwardStop)
	mux.HandleFunc("POST /api/portforward/{id}/stop", s.handleForwardStop)
	mux.HandleFunc("GET /api/workloads/{resource}/{namespace}/{name}/logs", s.handleWorkloadLogs)
	mux.HandleFunc("GET /api/secrets/{namespace}/{name}", s.handleSecretGet)
	mux.HandleFunc("GET /api/secrets/{namespace}/{name}/value", s.handleSecretValue)
	mux.HandleFunc("POST /api/secrets/{namespace}/{name}", s.handleSecretSave)
	// Clusters, Helm releases and GitOps, sign-in.
	s.registerClusterRoutes(mux)
	s.registerGitOpsRoutes(mux)
	s.registerAuthRoutes(mux)

	static, _ := fs.Sub(uiFS, "ui")
	files := http.FileServerFS(static)
	mux.Handle("GET /", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Revalidate every load, so upgrading kz never serves a stale UI.
		w.Header().Set("Cache-Control", "no-cache")
		files.ServeHTTP(w, r)
	}))

	return s.secure(s.requireLogin(mux))
}

// ListenAndServe runs the server until ctx is cancelled.
func (s *Server) ListenAndServe(ctx context.Context) error {
	if s.opts.OIDC != nil && s.auth == nil {
		if err := s.SetupOIDC(ctx); err != nil {
			return err
		}
	}
	srv := &http.Server{
		Addr:              s.opts.Addr,
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() { errCh <- srv.ListenAndServe() }()
	defer s.forwards.stopAll()
	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return srv.Shutdown(shutdownCtx)
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}

// IsLoopback reports whether addr binds only to the local machine.
func IsLoopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// secure adds headers that keep the page from being framed or loading
// foreign scripts, rejects DNS-rebinding requests when bound to loopback, and
// requires a custom header + same origin on every POST (CSRF protection: a
// cross-site form cannot set custom headers).
func (s *Server) secure(next http.Handler) http.Handler {
	loopback := IsLoopback(s.opts.Addr) && s.opts.OIDC == nil
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")

		if loopback && !loopbackHost(r.Host) {
			http.Error(w, "forbidden host", http.StatusForbidden)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if r.Header.Get("X-KubeZilla") != "1" {
				http.Error(w, "missing X-KubeZilla header", http.StatusForbidden)
				return
			}
			if o := r.Header.Get("Origin"); o != "" && o != "http://"+r.Host && o != "https://"+r.Host {
				http.Error(w, "cross-origin request refused", http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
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

// ---- handlers ----

func (s *Server) handleConfig(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	cfg := map[string]any{
		"context":        s.cur.Load().context,
		"switchContexts": s.opts.SwitchContexts,
		"login":          s.opts.OIDC != nil,
		"version":        version.Version,
		"enableActions":  s.opts.EnableActions,
		"agentAPI":       discoverAgentAPI(s.kc(ctx).Typed.Discovery()),
		"policy":         s.policySummary(),
	}
	if c := s.cur.Load().clients.Config; c != nil {
		cfg["server"] = c.Host
	}
	if v, err := s.kc(ctx).Typed.Discovery().ServerVersion(); err == nil {
		cfg["kubernetesVersion"] = v.GitVersion
	}
	writeJSON(w, cfg)
}

type overview struct {
	Nodes struct {
		Total int `json:"total"`
		Ready int `json:"ready"`
	} `json:"nodes"`
	Pods struct {
		Total    int            `json:"total"`
		ByHealth map[string]int `json:"byHealth"`
	} `json:"pods"`
	Agents struct {
		Installed  bool `json:"installed"`
		Total      int  `json:"total"`
		Ready      int  `json:"ready"`
		Privileged int  `json:"privileged"`
		Unisolated int  `json:"unisolated"`
	} `json:"agents"`
	Findings map[string]int `json:"findings"`
	Errors   []string       `json:"errors,omitempty"`
}

func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	ns := r.URL.Query().Get("namespace")
	var ov overview
	ov.Pods.ByHealth = map[string]int{}
	ov.Findings = map[string]int{}

	if nodes, err := s.kc(ctx).Typed.CoreV1().Nodes().List(ctx, metav1.ListOptions{}); err != nil {
		ov.Errors = append(ov.Errors, "nodes: "+err.Error())
	} else {
		ov.Nodes.Total = len(nodes.Items)
		for _, n := range nodes.Items {
			for _, c := range n.Status.Conditions {
				if c.Type == corev1.NodeReady && c.Status == corev1.ConditionTrue {
					ov.Nodes.Ready++
				}
			}
		}
	}

	pods, err := s.listPods(ctx, ns)
	if err != nil {
		ov.Errors = append(ov.Errors, "pods: "+err.Error())
	}
	ov.Pods.Total = len(pods)
	for i := range pods {
		ov.Pods.ByHealth[podRow(&pods[i]).Health]++
	}

	av := listAgents(ctx, s.kc(ctx).Dynamic, discoverAgentAPI(s.kc(ctx).Typed.Discovery()), ns, pods)
	ov.Agents.Installed = av.API.Installed
	ov.Agents.Total = len(av.Sandboxes)
	for _, sb := range av.Sandboxes {
		if sb.Ready == "True" {
			ov.Agents.Ready++
		}
		if sb.Privileged {
			ov.Agents.Privileged++
		}
		if sb.Isolation == "runc" {
			ov.Agents.Unisolated++
		}
	}
	ov.Errors = append(ov.Errors, av.Errors...)

	findings, _ := analyzer.DefaultRegistry().Run(ctx, s.kc(ctx).Typed, analyzer.Scope{Namespace: ns})
	for _, f := range findings {
		ov.Findings[string(f.Severity)]++
	}
	writeJSON(w, ov)
}

func (s *Server) handleNamespaces(w http.ResponseWriter, r *http.Request) {
	l, err := s.kc(r.Context()).Typed.CoreV1().Namespaces().List(r.Context(), metav1.ListOptions{})
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	names := make([]string, 0, len(l.Items))
	for _, n := range l.Items {
		names = append(names, n.Name)
	}
	sort.Strings(names)
	writeJSON(w, names)
}

func (s *Server) listPods(ctx context.Context, ns string) ([]corev1.Pod, error) {
	l, err := s.kc(ctx).Typed.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	items := l.Items
	sort.Slice(items, func(i, j int) bool {
		if items[i].Namespace != items[j].Namespace {
			return items[i].Namespace < items[j].Namespace
		}
		return items[i].Name < items[j].Name
	})
	return items, nil
}

func (s *Server) handlePods(w http.ResponseWriter, r *http.Request) {
	pods, err := s.listPods(r.Context(), r.URL.Query().Get("namespace"))
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	rows := make([]PodRow, 0, len(pods))
	for i := range pods {
		rows = append(rows, podRow(&pods[i]))
	}
	writeJSON(w, rows)
}

const maxLogBytes = 512 * 1024

func (s *Server) handlePodLogs(w http.ResponseWriter, r *http.Request) {
	ns, name := r.PathValue("namespace"), r.PathValue("name")
	tail := int64(300)
	if t, err := strconv.ParseInt(r.URL.Query().Get("tail"), 10, 64); err == nil && t > 0 && t <= 5000 {
		tail = t
	}
	limit := int64(maxLogBytes)
	opts := &corev1.PodLogOptions{
		Container:  r.URL.Query().Get("container"),
		TailLines:  &tail,
		LimitBytes: &limit,
		Previous:   r.URL.Query().Get("previous") == "true",
	}
	b, err := s.kc(r.Context()).Typed.CoreV1().Pods(ns).GetLogs(name, opts).DoRaw(r.Context())
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write(b)
}

func (s *Server) handlePodDelete(w http.ResponseWriter, r *http.Request) {
	ns, name := r.PathValue("namespace"), r.PathValue("name")
	if !s.allow(w, r, governance.ActionDelete, "Pod "+ns+"/"+name) {
		return
	}
	err := s.kc(r.Context()).Typed.CoreV1().Pods(ns).Delete(r.Context(), name, metav1.DeleteOptions{})
	s.recordAudit(r.Context(), "DeletePod", "Pod "+ns+"/"+name, err)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, map[string]string{"result": "deleted"})
}

func (s *Server) handleAgents(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	ns := r.URL.Query().Get("namespace")
	pods, err := s.listPods(ctx, ns)
	view := listAgents(ctx, s.kc(ctx).Dynamic, discoverAgentAPI(s.kc(ctx).Typed.Discovery()), ns, pods)
	if err != nil {
		view.Errors = append(view.Errors, "pods: "+err.Error())
	}
	writeJSON(w, view)
}

func (s *Server) handleFindings(w http.ResponseWriter, r *http.Request) {
	findings, err := analyzer.DefaultRegistry().Run(r.Context(), s.kc(r.Context()).Typed, analyzer.Scope{Namespace: r.URL.Query().Get("namespace")})
	resp := map[string]any{"findings": nonNil(findings)}
	if err != nil {
		resp["error"] = err.Error()
	}
	writeJSON(w, resp)
}

func (s *Server) handleDiagnose(w http.ResponseWriter, r *http.Request) {
	provider, err := s.provider()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	d, err := agent.New(s.kc(ctx).Typed, provider).Diagnose(ctx, analyzer.Scope{Namespace: r.URL.Query().Get("namespace")})
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, map[string]any{
		"model":      provider.Name(),
		"summary":    d.Summary,
		"rootCause":  d.RootCause,
		"confidence": d.Confidence,
		"findings":   nonNil(d.Findings),
	})
}

func (s *Server) handleAudit(w http.ResponseWriter, r *http.Request) {
	entries := s.audit.list()
	if s.opts.OIDC != nil {
		// On a shared dashboard each user sees their own actions; the process
		// log keeps everyone's.
		me := userOf(r.Context()).Name
		mine := entries[:0]
		for _, e := range entries {
			if e.Actor == me {
				mine = append(mine, e)
			}
		}
		entries = mine
	}
	writeJSON(w, entries)
}

// ---- helpers ----

func nonNil(f []analyzer.Finding) []analyzer.Finding {
	if f == nil {
		return []analyzer.Finding{}
	}
	return f
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, err error) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
}
