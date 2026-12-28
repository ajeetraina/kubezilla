package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ajeetraina/kubezilla/internal/kube"

	"k8s.io/client-go/discovery/cached/memory"
	"k8s.io/client-go/restmapper"
)

// cluster is everything that belongs to one kubeconfig context. It is
// replaced as a whole on a context switch, so a request never mixes the
// clients of one cluster with the REST mapper (discovery cache) of another.
type cluster struct {
	clients *kube.Clients
	context string
	mapper  *restmapper.DeferredDiscoveryRESTMapper
}

func newCluster(c *kube.Clients, contextName string) *cluster {
	return &cluster{
		clients: c,
		context: contextName,
		mapper:  restmapper.NewDeferredDiscoveryRESTMapper(memory.NewMemCacheClient(c.Typed.Discovery())),
	}
}

type clientsKey struct{}

// kc returns the clients for this request: the signed-in user's impersonating
// clients in OIDC mode, otherwise the current context's clients.
func (s *Server) kc(ctx context.Context) *kube.Clients {
	if c, ok := ctx.Value(clientsKey{}).(*kube.Clients); ok && c != nil {
		return c
	}
	return s.cur.Load().clients
}

// restMapper resolves kinds to resources for the current cluster; it is reset
// lazily when a kind is unknown (e.g. a CRD installed after start-up).
func (s *Server) restMapper() *restmapper.DeferredDiscoveryRESTMapper {
	return s.cur.Load().mapper
}

func (s *Server) registerClusterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/contexts", s.handleContexts)
	mux.HandleFunc("POST /api/contexts/switch", s.handleContextSwitch)
}

func (s *Server) handleContexts(w http.ResponseWriter, _ *http.Request) {
	cur := s.cur.Load().context
	resp := map[string]any{"current": cur, "switchable": s.opts.SwitchContexts, "contexts": []kube.Context{}}
	if !s.opts.SwitchContexts {
		writeJSON(w, resp)
		return
	}
	ctxs, fileCurrent, err := kube.ListContexts(s.opts.Kubeconfig)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	if cur == "" {
		resp["current"] = fileCurrent
	}
	resp["contexts"] = ctxs
	writeJSON(w, resp)
}

// handleContextSwitch rebuilds the clients for another kubeconfig context and
// swaps them in atomically. The kubeconfig file itself is never modified.
func (s *Server) handleContextSwitch(w http.ResponseWriter, r *http.Request) {
	if !s.opts.SwitchContexts {
		writeErr(w, http.StatusForbidden, errors.New("switching clusters is disabled in this mode"))
		return
	}
	var in struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&in); err != nil || strings.TrimSpace(in.Name) == "" {
		writeErr(w, http.StatusBadRequest, errors.New("name is required"))
		return
	}
	ctxs, _, err := kube.ListContexts(s.opts.Kubeconfig)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	idx := sort.Search(len(ctxs), func(i int) bool { return ctxs[i].Name >= in.Name })
	if idx == len(ctxs) || ctxs[idx].Name != in.Name {
		writeErr(w, http.StatusNotFound, fmt.Errorf("no context %q in the kubeconfig", in.Name))
		return
	}

	s.switchMu.Lock()
	defer s.switchMu.Unlock()
	build := s.opts.NewClients
	if build == nil {
		build = kube.NewForContext
	}
	c, err := build(s.opts.Kubeconfig, in.Name)
	if err == nil {
		// Fail fast on an unreachable cluster rather than swapping to it.
		_, err = pingCluster(c, 10*time.Second)
	}
	from := s.cur.Load().context
	s.recordAudit(r.Context(), "SwitchContext", fmt.Sprintf("%s → %s", orDefault(from, "(default)"), in.Name), err)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	s.cur.Store(newCluster(c, in.Name))
	s.users.reset()
	s.fixes.expirePlanned()
	resp := map[string]any{"current": in.Name}
	if c.Config != nil {
		resp["server"] = c.Config.Host
	}
	writeJSON(w, resp)
}

// pingCluster checks the cluster answers discovery within d.
func pingCluster(c *kube.Clients, d time.Duration) (string, error) {
	type res struct {
		v   string
		err error
	}
	ch := make(chan res, 1)
	go func() {
		v, err := c.Typed.Discovery().ServerVersion()
		if err != nil {
			ch <- res{err: err}
			return
		}
		ch <- res{v: v.GitVersion}
	}()
	select {
	case r := <-ch:
		return r.v, r.err
	case <-time.After(d):
		return "", fmt.Errorf("cluster did not answer within %s", d)
	}
}

func orDefault(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

// ---- per-user impersonating clients (OIDC mode) ----

const userClientsTTL = 15 * time.Minute

type userClientsEntry struct {
	c       *kube.Clients
	base    *kube.Clients
	expires time.Time
}

// userClients caches one impersonating client set per signed-in identity, so
// requests reuse connections instead of building clients every time.
type userClients struct {
	mu sync.Mutex
	m  map[string]userClientsEntry
}

func newUserClients() *userClients { return &userClients{m: map[string]userClientsEntry{}} }

func (u *userClients) get(base *kube.Clients, user string, groups []string) (*kube.Clients, error) {
	key := user + "\x00" + strings.Join(groups, "\x00")
	now := time.Now()
	u.mu.Lock()
	defer u.mu.Unlock()
	if e, ok := u.m[key]; ok && e.base == base && now.Before(e.expires) {
		return e.c, nil
	}
	c, err := kube.Impersonate(base, user, groups)
	if err != nil {
		return nil, err
	}
	if len(u.m) >= 512 {
		for k, e := range u.m {
			if now.After(e.expires) || len(u.m) >= 512 {
				delete(u.m, k)
			}
		}
	}
	u.m[key] = userClientsEntry{c: c, base: base, expires: now.Add(userClientsTTL)}
	return c, nil
}

func (u *userClients) reset() {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.m = map[string]userClientsEntry{}
}
