package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/ajeetraina/kubezilla/internal/analyzer"
	"github.com/ajeetraina/kubezilla/internal/llm"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"sigs.k8s.io/yaml"
)

type chatRequest struct {
	Messages []struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	} `json:"messages"`
}

const (
	maxChatTurns    = 20
	maxContextBytes = 60 << 10
)

const podChatPrompt = `You are KubeZilla, an expert Kubernetes SRE embedded in a dashboard.
The user is "talking to" one pod. You are given a live snapshot of it below:
spec, status, owner, recent events and recent logs. Secret values are redacted.

Answer from the snapshot. Be concrete: quote the log line, event or field you
rely on. If the snapshot cannot answer the question, say what to check and give
the exact kubectl command. Never claim you ran a command or changed anything —
you are read-only; the user acts from the dashboard. Keep answers short and use
Markdown (bullets, ` + "`code`" + `).`

const clusterChatPrompt = `You are KubeZilla, an expert Kubernetes SRE embedded in a dashboard.
You are given a live snapshot of the cluster (or one namespace): nodes, workload
health and KubeZilla's findings. Answer from the snapshot, cite the resources
you rely on, and give exact kubectl commands when the user should look further.
Never claim you ran a command or changed anything. Keep answers short; use Markdown.`

func (s *Server) handlePodChat(w http.ResponseWriter, r *http.Request) {
	ns, name := r.PathValue("namespace"), r.PathValue("name")
	s.chat(w, r, podChatPrompt, func(ctx context.Context) (string, error) {
		return s.podSnapshot(ctx, ns, name)
	})
}

func (s *Server) handleClusterChat(w http.ResponseWriter, r *http.Request) {
	ns := r.URL.Query().Get("namespace")
	s.chat(w, r, clusterChatPrompt, func(ctx context.Context) (string, error) {
		return s.clusterSnapshot(ctx, ns)
	})
}

func (s *Server) chat(w http.ResponseWriter, r *http.Request, system string, snapshot func(context.Context) (string, error)) {
	var in chatRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 256<<10)).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if len(in.Messages) == 0 {
		writeErr(w, http.StatusBadRequest, errors.New("no messages"))
		return
	}
	provider, err := s.provider()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
	defer cancel()

	snap, err := snapshot(ctx)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	msgs := in.Messages
	if len(msgs) > maxChatTurns {
		msgs = msgs[len(msgs)-maxChatTurns:]
	}
	var conv []llm.Message
	for _, m := range msgs {
		role := llm.RoleUser
		if m.Role == "assistant" {
			role = llm.RoleAssistant
		}
		conv = append(conv, llm.Message{Role: role, Content: m.Content})
	}
	// The snapshot rides on the first user turn so every provider sees it,
	// whatever it does with system prompts.
	if conv[0].Role != llm.RoleUser {
		conv = append([]llm.Message{{Role: llm.RoleUser, Content: "(start)"}}, conv...)
	}
	conv[0].Content = "Live snapshot (taken " + time.Now().UTC().Format(time.RFC3339) + "):\n\n" + snap + "\n\n---\n\n" + conv[0].Content

	req := llm.Request{System: system, Messages: conv, MaxTokens: 1500}
	if r.URL.Query().Get("stream") == "1" {
		s.streamChat(ctx, w, provider, req, len(snap))
		return
	}
	start := time.Now()
	resp, err := provider.Complete(ctx, req)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	model := resp.Model
	if model == "" {
		model = provider.Name()
	}
	writeJSON(w, map[string]any{"reply": resp.Text, "model": model, "latencyMs": time.Since(start).Milliseconds(), "contextBytes": len(snap)})
}

// secretish matches env var names whose literal values should not leave the
// cluster in a prompt.
var secretish = regexp.MustCompile(`(?i)(pass|secret|token|key|credential|auth|cert|private|dsn|conn)`)

func (s *Server) podSnapshot(ctx context.Context, ns, name string) (string, error) {
	pod, err := s.clients.Typed.CoreV1().Pods(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return "", err
	}
	p := pod.DeepCopy()
	p.ManagedFields = nil
	delete(p.Annotations, "kubectl.kubernetes.io/last-applied-configuration")
	for _, list := range [][]corev1.Container{p.Spec.InitContainers, p.Spec.Containers} {
		for i := range list {
			for j := range list[i].Env {
				if e := &list[i].Env[j]; e.Value != "" && secretish.MatchString(e.Name) {
					e.Value = "<redacted>"
				}
			}
		}
	}

	var b strings.Builder
	y, _ := yaml.Marshal(p)
	fmt.Fprintf(&b, "## Pod %s/%s\n```yaml\n%s```\n", ns, name, y)

	evs, err := s.clients.Typed.CoreV1().Events(ns).List(ctx, metav1.ListOptions{
		FieldSelector: fields.Set{"involvedObject.name": name, "involvedObject.kind": "Pod"}.AsSelector().String(),
	})
	if err == nil && len(evs.Items) > 0 {
		b.WriteString("\n## Events (oldest first)\n")
		for _, e := range lastEvents(evs.Items, 25) {
			fmt.Fprintf(&b, "- %s %s x%d: %s\n", e.Type, e.Reason, max(e.Count, 1), e.Message)
		}
	}

	for _, c := range pod.Spec.Containers {
		restarted := false
		for _, cs := range pod.Status.ContainerStatuses {
			if cs.Name == c.Name && cs.RestartCount > 0 {
				restarted = true
			}
		}
		if logs := s.tailLogs(ctx, ns, name, c.Name, false, 120); logs != "" {
			fmt.Fprintf(&b, "\n## Logs: container %s (last 120 lines)\n```\n%s\n```\n", c.Name, logs)
		}
		if restarted {
			if logs := s.tailLogs(ctx, ns, name, c.Name, true, 80); logs != "" {
				fmt.Fprintf(&b, "\n## Logs: container %s, PREVIOUS run before last restart (last 80 lines)\n```\n%s\n```\n", c.Name, logs)
			}
		}
	}
	return clip(b.String()), nil
}

func (s *Server) tailLogs(ctx context.Context, ns, pod, container string, previous bool, lines int64) string {
	limit := int64(24 << 10)
	raw, err := s.clients.Typed.CoreV1().Pods(ns).GetLogs(pod, &corev1.PodLogOptions{
		Container: container, TailLines: &lines, LimitBytes: &limit, Previous: previous,
	}).DoRaw(ctx)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

func lastEvents(items []corev1.Event, n int) []corev1.Event {
	if len(items) > n {
		items = items[len(items)-n:]
	}
	return items
}

func (s *Server) clusterSnapshot(ctx context.Context, ns string) (string, error) {
	var b strings.Builder
	scope := "whole cluster"
	if ns != "" {
		scope = "namespace " + ns
	}
	fmt.Fprintf(&b, "Scope: %s\n", scope)
	if v, err := s.clients.Typed.Discovery().ServerVersion(); err == nil {
		fmt.Fprintf(&b, "Kubernetes %s\n", v.GitVersion)
	}
	if nodes, err := s.clients.Typed.CoreV1().Nodes().List(ctx, metav1.ListOptions{}); err == nil {
		b.WriteString("\n## Nodes\n")
		for _, n := range nodes.Items {
			ready := "NotReady"
			for _, c := range n.Status.Conditions {
				if c.Type == corev1.NodeReady && c.Status == corev1.ConditionTrue {
					ready = "Ready"
				}
			}
			fmt.Fprintf(&b, "- %s %s kubelet=%s cpu=%s mem=%s\n", n.Name, ready, n.Status.NodeInfo.KubeletVersion,
				n.Status.Allocatable.Cpu(), n.Status.Allocatable.Memory())
		}
	}
	pods, err := s.listPods(ctx, ns)
	if err != nil {
		return "", err
	}
	b.WriteString("\n## Pods (name status ready restarts node)\n")
	for i := range pods {
		row := podRow(&pods[i])
		fmt.Fprintf(&b, "- %s/%s %s %s %d %s\n", row.Namespace, row.Name, row.Status, row.Ready, row.Restarts, row.Node)
	}
	findings, _ := analyzer.DefaultRegistry().Run(ctx, s.clients.Typed, analyzer.Scope{Namespace: ns})
	if len(findings) > 0 {
		b.WriteString("\n## KubeZilla findings\n")
		for _, f := range findings {
			fmt.Fprintf(&b, "- [%s] %s: %s — %s\n", f.Severity, f.Resource, f.Reason, f.Message)
		}
	}
	return clip(b.String()), nil
}

func clip(s string) string {
	if len(s) > maxContextBytes {
		return s[:maxContextBytes] + "\n…(snapshot truncated)"
	}
	return s
}
