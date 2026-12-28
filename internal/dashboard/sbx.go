package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/ajeetraina/kubezilla/internal/governance"
)

// Docker Sandboxes (the sbx CLI) run each agent in its own microVM, with its
// own kernel and Docker daemon, on the developer's machine. When the
// dashboard runs locally and sbx is installed, the Sandboxes view manages
// them next to the cluster's sandboxes, under the same policy.

// sbxBackend shells out to sbx. Tests replace run and lookPath.
type sbxBackend struct {
	local    bool
	lookPath func(string) (string, error)
	run      func(ctx context.Context, args ...string) ([]byte, error)
}

func newSbxBackend(local bool) *sbxBackend {
	b := &sbxBackend{local: local, lookPath: exec.LookPath}
	b.run = func(ctx context.Context, args ...string) ([]byte, error) {
		path, err := b.lookPath("sbx")
		if err != nil {
			return nil, err
		}
		cmd := exec.CommandContext(ctx, path, append([]string{"--no-input"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			msg := strings.TrimSpace(string(out))
			if len(msg) > 600 {
				msg = msg[len(msg)-600:]
			}
			return out, fmt.Errorf("sbx %s: %v: %s", args[0], err, msg)
		}
		return out, nil
	}
	return b
}

type sbxStatus struct {
	Available bool   `json:"available"`
	Reason    string `json:"reason,omitempty"`
	Version   string `json:"version,omitempty"`
}

func (b *sbxBackend) status() sbxStatus {
	if !b.local {
		return sbxStatus{Reason: "Docker Sandboxes are managed only when the dashboard runs on your own machine."}
	}
	if _, err := b.lookPath("sbx"); err != nil {
		return sbxStatus{Reason: "Install the sbx CLI to run microVM sandboxes on this machine: https://docs.docker.com/ai/sandboxes/"}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := b.run(ctx, "version")
	if err != nil {
		return sbxStatus{Reason: err.Error()}
	}
	v := strings.Fields(strings.TrimSpace(string(out)))
	st := sbxStatus{Available: true}
	for i, f := range v {
		if i > 0 && len(f) > 1 && f[0] == 'v' && f[1] >= '0' && f[1] <= '9' {
			st.Version = f
			break
		}
	}
	return st
}

// SbxSandbox is one Docker Sandbox as `sbx ls --json` reports it.
type SbxSandbox struct {
	Name       string   `json:"name"`
	ID         string   `json:"id"`
	Agent      string   `json:"agent"`
	Status     string   `json:"status"`
	Workspaces []string `json:"workspaces,omitempty"`
	CreatedAt  string   `json:"created_at,omitempty"`
	LastUsedAt string   `json:"last_used_at,omitempty"`
}

func (s *Server) handleSbxList(w http.ResponseWriter, r *http.Request) {
	st := s.sbx.status()
	out := map[string]any{"status": st, "sandboxes": []SbxSandbox{}}
	if !st.Available {
		writeJSON(w, out)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	raw, err := s.sbx.run(ctx, "ls", "--json")
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	var list []SbxSandbox
	if err := json.Unmarshal(raw, &list); err != nil {
		writeErr(w, http.StatusBadGateway, fmt.Errorf("could not read sbx ls output: %w", err))
		return
	}
	if list == nil {
		list = []SbxSandbox{}
	}
	out["sandboxes"] = list
	writeJSON(w, out)
}

var (
	sbxName   = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,61}[a-z0-9]$`)
	sbxAgents = []string{"shell", "claude", "codex", "copilot", "cursor", "docker-agent", "gemini", "kiro", "opencode"}
	sbxMemory = regexp.MustCompile(`^[0-9]+[mMgG]$`)
)

type sbxRequest struct {
	Name     string `json:"name"`
	Agent    string `json:"agent"`
	Image    string `json:"image,omitempty"`
	CPUs     int    `json:"cpus,omitempty"`
	Memory   string `json:"memory,omitempty"` // 512m, 2g
	DenyHost string `json:"denyHost,omitempty"`
}

// sbxArgs builds `sbx create` with no host workspace: the agent works in the
// microVM's own filesystem, so nothing on the machine is exposed to it.
func sbxArgs(in sbxRequest) []string {
	args := []string{"create", "--no-progress", "--name", in.Name}
	if in.CPUs > 0 {
		args = append(args, "--cpus", strconv.Itoa(in.CPUs))
	}
	if in.Memory != "" {
		args = append(args, "--memory", in.Memory)
	}
	if in.Image != "" {
		args = append(args, "--template", in.Image)
	}
	for _, h := range strings.FieldsFunc(in.DenyHost, func(r rune) bool { return r == ',' || r == ' ' }) {
		args = append(args, "--deny-network", h)
	}
	return append(args, in.Agent)
}

// sbxMemoryQuantity converts sbx's 512m / 2g to a Kubernetes quantity.
func sbxMemoryQuantity(m string) string {
	if m == "" {
		return ""
	}
	n, unit := m[:len(m)-1], strings.ToLower(m[len(m)-1:])
	return n + map[string]string{"m": "Mi", "g": "Gi"}[unit]
}

func (s *Server) handleSbxCreate(w http.ResponseWriter, r *http.Request) {
	var in sbxRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	in.Agent = firstNonEmptyStr(in.Agent, "shell")
	if in.Name == "" {
		in.Name = "kz-" + in.Agent + "-" + newID()[:5]
	}
	switch {
	case !sbxName.MatchString(in.Name) || in.Name == "default":
		writeErr(w, http.StatusBadRequest, fmt.Errorf("name %q must be 2-63 lowercase letters, digits or hyphens", in.Name))
		return
	case !contains(sbxAgents, in.Agent):
		writeErr(w, http.StatusBadRequest, fmt.Errorf("unknown agent %q", in.Agent))
		return
	case in.Memory != "" && !sbxMemory.MatchString(in.Memory):
		writeErr(w, http.StatusBadRequest, errors.New("memory must look like 512m or 4g"))
		return
	case in.CPUs < 0 || in.CPUs > 16:
		writeErr(w, http.StatusBadRequest, errors.New("cpus must be between 0 (auto) and 16"))
		return
	case strings.ContainsAny(in.Image, " \t\n") || strings.HasPrefix(in.Image, "-") || strings.HasPrefix(in.DenyHost, "-"):
		writeErr(w, http.StatusBadRequest, errors.New("invalid image or host"))
		return
	}
	target := "docker-sandbox " + in.Name
	if !s.allow(w, r, governance.ActionSandboxCreate, target) {
		return
	}
	cpu := ""
	if in.CPUs > 0 {
		cpu = strconv.Itoa(in.CPUs)
	}
	// Docker Sandboxes have their own network policy (sbx policy); the
	// KubeZilla policy still bounds images and resources, and every one is a
	// microVM with its own kernel.
	d := s.policy.Sandbox(governance.SandboxRequest{Backend: "docker", Image: in.Image, CPU: cpu,
		Memory: sbxMemoryQuantity(in.Memory), Network: s.policy.Sandboxes.DefaultNetwork, KernelIsolated: true})
	if !d.Allowed {
		s.recordAudit(r.Context(), "CreateDockerSandbox", target, d.Err())
		writeErr(w, http.StatusForbidden, d.Err())
		return
	}
	if st := s.sbx.status(); !st.Available {
		writeErr(w, http.StatusFailedDependency, errors.New(st.Reason))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()
	_, err := s.sbx.run(ctx, sbxArgs(in)...)
	s.recordAudit(r.Context(), "CreateDockerSandbox("+in.Agent+")", target, err)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, map[string]any{"name": in.Name, "agent": in.Agent})
}

func (s *Server) handleSbxOp(w http.ResponseWriter, r *http.Request) {
	name, op := r.PathValue("name"), r.PathValue("op")
	if !sbxName.MatchString(name) {
		writeErr(w, http.StatusBadRequest, errors.New("bad sandbox name"))
		return
	}
	target := "docker-sandbox " + name
	var args []string
	action := governance.ActionScale
	switch op {
	case "stop":
		args = []string{"stop", name}
	case "rm":
		args, action = []string{"rm", "--force", name}, governance.ActionDelete
	default:
		writeErr(w, http.StatusBadRequest, fmt.Errorf("unknown operation %q", op))
		return
	}
	if !s.allow(w, r, action, target) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	_, err := s.sbx.run(ctx, args...)
	s.recordAudit(r.Context(), map[string]string{"stop": "StopDockerSandbox", "rm": "DeleteDockerSandbox"}[op], target, err)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, map[string]string{"result": op})
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}
