package kube

import (
	"errors"
	"fmt"
	"sort"

	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

// Context is one kubeconfig context, as shown in the dashboard's cluster
// picker. It never carries credentials.
type Context struct {
	Name      string `json:"name"`
	Cluster   string `json:"cluster"`
	Server    string `json:"server,omitempty"`
	User      string `json:"user,omitempty"`
	Namespace string `json:"namespace,omitempty"`
}

func loadingRules(kubeconfigPath string) *clientcmd.ClientConfigLoadingRules {
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	if kubeconfigPath != "" {
		rules.ExplicitPath = kubeconfigPath
	}
	return rules
}

// ListContexts reads the kubeconfig (same precedence as New) and returns its
// contexts sorted by name, plus the file's current-context. It only reads the
// file; it never writes to it.
func ListContexts(kubeconfigPath string) ([]Context, string, error) {
	raw, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(loadingRules(kubeconfigPath), &clientcmd.ConfigOverrides{}).RawConfig()
	if err != nil {
		return nil, "", fmt.Errorf("load kubeconfig: %w", err)
	}
	out := make([]Context, 0, len(raw.Contexts))
	for name, c := range raw.Contexts {
		ctx := Context{Name: name, Cluster: c.Cluster, User: c.AuthInfo, Namespace: c.Namespace}
		if cl, ok := raw.Clusters[c.Cluster]; ok {
			ctx.Server = cl.Server
		}
		out = append(out, ctx)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, raw.CurrentContext, nil
}

// NewForContext builds clients for a named kubeconfig context without
// changing the kubeconfig's current-context. An empty name means the
// kubeconfig's current context (like New, but without the in-cluster
// fallback).
func NewForContext(kubeconfigPath, contextName string) (*Clients, error) {
	cc := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(loadingRules(kubeconfigPath), &clientcmd.ConfigOverrides{CurrentContext: contextName})
	cfg, err := cc.ClientConfig()
	if err != nil {
		return nil, fmt.Errorf("load context %q: %w", contextName, err)
	}
	return FromConfig(cfg)
}

// NewInCluster builds clients from the pod's service account.
func NewInCluster() (*Clients, error) {
	cfg, err := rest.InClusterConfig()
	if err != nil {
		return nil, fmt.Errorf("in-cluster config: %w", err)
	}
	return FromConfig(cfg)
}

// FromConfig builds typed and dynamic clients for a REST config.
func FromConfig(cfg *rest.Config) (*Clients, error) {
	typed, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("build typed client: %w", err)
	}
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("build dynamic client: %w", err)
	}
	return &Clients{Typed: typed, Dynamic: dyn, Config: cfg}, nil
}

// Impersonate returns clients that act as the given user and groups on top of
// base's credentials (Impersonate-User / Impersonate-Group headers), so the
// API server applies that user's RBAC. base's identity only needs the
// "impersonate" verb on users and groups.
func Impersonate(base *Clients, user string, groups []string) (*Clients, error) {
	if base == nil || base.Config == nil {
		return nil, errors.New("impersonation needs a REST config")
	}
	if user == "" {
		return nil, errors.New("impersonation needs a user name")
	}
	cfg := rest.CopyConfig(base.Config)
	cfg.Impersonate = rest.ImpersonationConfig{UserName: user, Groups: append([]string(nil), groups...)}
	return FromConfig(cfg)
}
