// Package agent implements KubeZilla's control loop:
// observe → reason → plan → gate → act → verify → learn.
//
// This package wires the read-only analyzers, the LLM reasoning layer, the
// typed remediation plan, and the sandboxed executor together behind an
// autonomy gate.
package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/ajeetraina/kubezilla/internal/analyzer"
	"github.com/ajeetraina/kubezilla/internal/llm"
	"github.com/ajeetraina/kubezilla/internal/remediation"

	"k8s.io/client-go/kubernetes"
)

// Autonomy is how much KubeZilla is allowed to act on its own.
type Autonomy string

const (
	// AutonomyObserve diagnoses only; never mutates.
	AutonomyObserve Autonomy = "observe"
	// AutonomyAssisted proposes a fix and requires human approval to apply.
	AutonomyAssisted Autonomy = "assisted"
	// AutonomyAutoSafe auto-applies allow-listed low-risk fixes.
	AutonomyAutoSafe Autonomy = "auto-safe"
	// AutonomyAutonomous runs the full loop within the policy budget.
	AutonomyAutonomous Autonomy = "autonomous"
)

// Options configure an agent run.
type Options struct {
	Autonomy Autonomy
	Scope    analyzer.Scope
}

// Diagnosis is the result of observe + reason for one scope.
type Diagnosis struct {
	Findings   []analyzer.Finding
	Summary    string
	RootCause  string
	Confidence float64
	// Model is the model that produced the hypothesis, when one did.
	Model string
	Plan  *remediation.Plan // nil unless a remediation was requested
}

// Agent is the autonomous SRE.
type Agent struct {
	client    kubernetes.Interface
	llm       llm.Provider
	analyzers *analyzer.Registry
}

// New builds an Agent.
func New(client kubernetes.Interface, provider llm.Provider) *Agent {
	return &Agent{
		client:    client,
		llm:       provider,
		analyzers: analyzer.DefaultRegistry(),
	}
}

// Observe runs the read-only analyzers.
func (a *Agent) Observe(ctx context.Context, scope analyzer.Scope) ([]analyzer.Finding, error) {
	findings, err := a.analyzers.Run(ctx, a.client, scope)
	sort.SliceStable(findings, func(i, j int) bool {
		return severityRank(findings[i].Severity) > severityRank(findings[j].Severity)
	})
	return findings, err
}

// Diagnose runs observe + reason: it gathers findings and asks the LLM for a
// ranked root-cause hypothesis. It never mutates the cluster.
func (a *Agent) Diagnose(ctx context.Context, scope analyzer.Scope) (*Diagnosis, error) {
	findings, err := a.Observe(ctx, scope)
	if err != nil {
		// Analyzer errors are non-fatal; we still reason over what we got.
		// Stderr, so a stdio protocol on stdout (kz mcp) stays clean.
		fmt.Fprintf(os.Stderr, "warning: some analyzers failed: %v\n", err)
	}
	return a.Reason(ctx, findings), nil
}

// Reason asks the LLM for a root-cause hypothesis over the given findings.
// It never fails: when the model is unavailable the findings are returned
// with a summary saying so.
func (a *Agent) Reason(ctx context.Context, findings []analyzer.Finding) *Diagnosis {
	d := &Diagnosis{Findings: findings}
	if len(findings) == 0 {
		d.Summary = "No problems detected. 🦖 Cluster looks healthy in scope."
		return d
	}

	resp, err := a.llm.Complete(ctx, llm.Request{
		System:   reasonSystemPrompt,
		Messages: []llm.Message{{Role: llm.RoleUser, Content: renderFindings(findings)}},
		JSON:     true,
	})
	if err != nil {
		// Reasoning is best-effort; findings are still useful on their own.
		d.Summary = fmt.Sprintf("%d finding(s) detected. LLM reasoning unavailable: %v", len(findings), err)
		return d
	}

	d.Model = resp.Model
	var hyp hypothesis
	if perr := json.Unmarshal([]byte(extractJSON(resp.Text)), &hyp); perr != nil {
		d.Summary = resp.Text
		return d
	}
	d.Summary = hyp.Summary
	d.RootCause = hyp.RootCause
	d.Confidence = hyp.Confidence
	return d
}

// reasonSystemPrompt instructs the model to act as an SRE and return structured
// JSON only.
const reasonSystemPrompt = `You are KubeZilla, an expert Kubernetes SRE.
Given a list of findings from a cluster, identify the single most likely root
cause. Be concrete and reference the specific resource and signal. Respond ONLY
with a JSON object of the form:
{"summary": string, "rootCause": string, "confidence": number between 0 and 1, "recommendation": string}`

type hypothesis struct {
	Summary        string  `json:"summary"`
	RootCause      string  `json:"rootCause"`
	Confidence     float64 `json:"confidence"`
	Recommendation string  `json:"recommendation"`
}

func renderFindings(findings []analyzer.Finding) string {
	var b strings.Builder
	b.WriteString("Findings from the cluster:\n")
	for _, f := range findings {
		fmt.Fprintf(&b, "- [%s] %s: %s — %s\n", f.Severity, f.Resource.String(), f.Reason, f.Message)
		for k, v := range f.Details {
			if v != "" {
				fmt.Fprintf(&b, "    %s=%s\n", k, v)
			}
		}
	}
	return b.String()
}

func severityRank(s analyzer.Severity) int {
	switch s {
	case analyzer.SeverityCritical:
		return 3
	case analyzer.SeverityWarning:
		return 2
	case analyzer.SeverityInfo:
		return 1
	default:
		return 0
	}
}

// extractJSON pulls the first JSON object out of a model response, tolerating
// stray markdown fences that some providers add.
func extractJSON(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "```json")
	s = strings.TrimPrefix(s, "```")
	s = strings.TrimSuffix(s, "```")
	start := strings.Index(s, "{")
	end := strings.LastIndex(s, "}")
	if start >= 0 && end > start {
		return s[start : end+1]
	}
	return s
}
