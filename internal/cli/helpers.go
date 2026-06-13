package cli

import (
	"github.com/ajeetraina/kubezilla/internal/analyzer"
	"github.com/ajeetraina/kubezilla/internal/kube"
	"github.com/ajeetraina/kubezilla/internal/llm"
)

func (gf *globalFlags) clients() (*kube.Clients, error) {
	return kube.New(gf.kubeconfig)
}

func (gf *globalFlags) newProvider() (llm.Provider, error) {
	return llm.New(llm.Config{Model: gf.model, Provider: gf.provider})
}

func (gf *globalFlags) scope() analyzer.Scope {
	return analyzer.Scope{Namespace: gf.namespace}
}

func severityIcon(s analyzer.Severity) string {
	switch s {
	case analyzer.SeverityCritical:
		return "🔴"
	case analyzer.SeverityWarning:
		return "🟡"
	default:
		return "🔵"
	}
}
