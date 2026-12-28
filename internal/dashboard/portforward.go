package dashboard

import (
	"github.com/ajeetraina/kubezilla/internal/kube"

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

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/httpstream"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/tools/portforward"
	"k8s.io/client-go/transport/spdy"
)

// maxForwards bounds how many local listeners the dashboard keeps open.
const maxForwards = 20

// Forward is one active port-forward, like a running `kubectl port-forward`.
type Forward struct {
	ID         string    `json:"id"`
	Namespace  string    `json:"namespace"`
	Kind       string    `json:"kind"` // pod | service
	Name       string    `json:"name"`
	Pod        string    `json:"pod"`
	Port       int       `json:"port"`       // the port that was asked for (service or pod port)
	RemotePort int       `json:"remotePort"` // the container port traffic lands on
	LocalPort  int       `json:"localPort"`
	URL        string    `json:"url"`
	Started    time.Time `json:"started"`
	LastError  string    `json:"lastError,omitempty"`

	stop func()
}

// forwardStore tracks active forwards. start is swappable for tests.
type forwardStore struct {
	mu    sync.Mutex
	items map[string]*Forward
	start func(kc *kube.Clients, ns, pod string, port int, onErr func(string)) (localPort int, stop func(), done <-chan struct{}, err error)
}

func newForwardStore() *forwardStore {
	return &forwardStore{items: map[string]*Forward{}, start: startPortForward}
}

func (f *forwardStore) list() []Forward {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]Forward, 0, len(f.items))
	for _, it := range f.items {
		out = append(out, *it)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Started.Before(out[j].Started) })
	return out
}

func (f *forwardStore) remove(id string) (*Forward, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	it, ok := f.items[id]
	if ok {
		delete(f.items, id)
	}
	return it, ok
}

// stopAll closes every forward; called when the dashboard shuts down.
func (f *forwardStore) stopAll() {
	f.mu.Lock()
	items := f.items
	f.items = map[string]*Forward{}
	f.mu.Unlock()
	for _, it := range items {
		it.stop()
	}
}

type forwardRequest struct {
	Namespace string `json:"namespace"`
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	Port      int    `json:"port"`
}

func (s *Server) handleForwardList(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, s.forwards.list())
}

// handleForwardStart opens 127.0.0.1:<free port> → pod (or a ready pod behind
// a service) and returns where to reach it.
func (s *Server) handleForwardStart(w http.ResponseWriter, r *http.Request) {
	if !s.opts.EnableActions {
		writeErr(w, http.StatusForbidden, errActionsDisabled)
		return
	}
	var in forwardRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	in.Kind = strings.ToLower(in.Kind)
	if in.Kind == "" {
		in.Kind = "pod"
	}
	if in.Namespace == "" || in.Name == "" || (in.Kind != "pod" && in.Kind != "service") || in.Port < 0 || in.Port > 65535 {
		writeErr(w, http.StatusBadRequest, errors.New("namespace, name and kind (pod or service) are required; port must be 1-65535"))
		return
	}
	if len(s.forwards.list()) >= maxForwards {
		writeErr(w, http.StatusTooManyRequests, fmt.Errorf("at most %d port-forwards at once; stop one first", maxForwards))
		return
	}
	target := fmt.Sprintf("%s %s/%s:%d", in.Kind, in.Namespace, in.Name, in.Port)

	pod, remote, asked, err := s.resolveForward(r.Context(), in)
	if err != nil {
		s.audit.record("PortForward", target, err)
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if in.Port == 0 {
		in.Port = asked
		target = fmt.Sprintf("%s %s/%s:%d", in.Kind, in.Namespace, in.Name, in.Port)
	}

	fw := &Forward{ID: newID(), Namespace: in.Namespace, Kind: in.Kind, Name: in.Name, Pod: pod, Port: in.Port, RemotePort: remote, Started: time.Now().UTC()}
	onErr := func(msg string) {
		s.forwards.mu.Lock()
		fw.LastError = msg
		s.forwards.mu.Unlock()
	}
	local, stop, done, err := s.forwards.start(s.kc(r.Context()), in.Namespace, pod, remote, onErr)
	if err != nil {
		s.audit.record("PortForward", target, err)
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	fw.LocalPort, fw.stop = local, stop
	fw.URL = fmt.Sprintf("http://127.0.0.1:%d/", local)

	s.forwards.mu.Lock()
	s.forwards.items[fw.ID] = fw
	s.forwards.mu.Unlock()
	s.audit.record("PortForward", fmt.Sprintf("%s → 127.0.0.1:%d (pod %s port %d)", target, local, pod, remote), nil)

	// Forget it when the tunnel dies on its own (pod deleted, node gone…).
	go func() {
		<-done
		if _, ok := s.forwards.remove(fw.ID); ok {
			s.audit.record("PortForwardEnded", target, errors.New("connection to the pod was lost"))
		}
	}()
	writeJSON(w, fw)
}

func (s *Server) handleForwardStop(w http.ResponseWriter, r *http.Request) {
	if !s.opts.EnableActions {
		writeErr(w, http.StatusForbidden, errActionsDisabled)
		return
	}
	fw, ok := s.forwards.remove(r.PathValue("id"))
	if !ok {
		writeErr(w, http.StatusNotFound, errors.New("no such port-forward"))
		return
	}
	fw.stop()
	s.audit.record("StopPortForward", fmt.Sprintf("%s %s/%s:%d (127.0.0.1:%d)", fw.Kind, fw.Namespace, fw.Name, fw.Port, fw.LocalPort), nil)
	writeJSON(w, map[string]string{"result": "stopped"})
}

// resolveForward picks the pod and container port to forward to, and the
// pod or service port it stands for (what port 0 resolved to). For a pod,
// port 0 means its first declared container port. For a service, port is a
// service port (0: the first one); the target is a ready pod behind its
// selector and the service port's targetPort, resolved by name if needed.
func (s *Server) resolveForward(ctx context.Context, in forwardRequest) (podName string, remote, asked int, err error) {
	core := s.kc(ctx).Typed.CoreV1()
	if in.Kind == "pod" {
		p, err := core.Pods(in.Namespace).Get(ctx, in.Name, metav1.GetOptions{})
		if err != nil {
			return "", 0, 0, err
		}
		if p.Status.Phase != corev1.PodRunning {
			return "", 0, 0, fmt.Errorf("pod %s is %s, not Running", in.Name, p.Status.Phase)
		}
		if in.Port > 0 {
			return p.Name, in.Port, in.Port, nil
		}
		for _, c := range p.Spec.Containers {
			for _, cp := range c.Ports {
				if cp.Protocol == "" || cp.Protocol == corev1.ProtocolTCP {
					return p.Name, int(cp.ContainerPort), int(cp.ContainerPort), nil
				}
			}
		}
		return "", 0, 0, errors.New("the pod declares no container ports; enter the port to forward")
	}

	svc, err := core.Services(in.Namespace).Get(ctx, in.Name, metav1.GetOptions{})
	if err != nil {
		return "", 0, 0, err
	}
	if len(svc.Spec.Selector) == 0 {
		return "", 0, 0, fmt.Errorf("service %s has no selector, so there is no pod to forward to", in.Name)
	}
	var sp *corev1.ServicePort
	for i := range svc.Spec.Ports {
		p := &svc.Spec.Ports[i]
		if (in.Port == 0 || int(p.Port) == in.Port) && (p.Protocol == "" || p.Protocol == corev1.ProtocolTCP) {
			sp = p
			break
		}
	}
	if sp == nil {
		return "", 0, 0, fmt.Errorf("service %s has no TCP port %d", in.Name, in.Port)
	}
	pods, err := core.Pods(in.Namespace).List(ctx, metav1.ListOptions{LabelSelector: labels.SelectorFromSet(svc.Spec.Selector).String()})
	if err != nil {
		return "", 0, 0, err
	}
	sort.Slice(pods.Items, func(i, j int) bool { return pods.Items[i].Name < pods.Items[j].Name })
	for i := range pods.Items {
		p := &pods.Items[i]
		if p.DeletionTimestamp != nil || p.Status.Phase != corev1.PodRunning || !podReady(p) {
			continue
		}
		if port, ok := targetPort(sp, p); ok {
			return p.Name, port, int(sp.Port), nil
		}
	}
	return "", 0, 0, fmt.Errorf("service %s has no ready pod serving port %d", in.Name, sp.Port)
}

func podReady(p *corev1.Pod) bool {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

// targetPort resolves a service port's targetPort against one pod.
func targetPort(sp *corev1.ServicePort, p *corev1.Pod) (int, bool) {
	switch {
	case sp.TargetPort.Type == intstr.String && sp.TargetPort.StrVal != "":
		for _, c := range p.Spec.Containers {
			for _, cp := range c.Ports {
				if cp.Name == sp.TargetPort.StrVal {
					return int(cp.ContainerPort), true
				}
			}
		}
		return 0, false
	case sp.TargetPort.IntValue() > 0:
		return sp.TargetPort.IntValue(), true
	default:
		return int(sp.Port), true
	}
}

// startPortForward opens the tunnel, preferring the WebSocket protocol and
// falling back to SPDY for older API servers (as kubectl does).
// kc carries the caller's identity (impersonated when signed in).
func startPortForward(kc *kube.Clients, ns, pod string, port int, onErr func(string)) (int, func(), <-chan struct{}, error) {
	if kc.Config == nil {
		return 0, nil, nil, errors.New("port-forward needs a kubeconfig")
	}
	u := kc.Typed.CoreV1().RESTClient().Post().Resource("pods").Namespace(ns).Name(pod).SubResource("portforward").URL()
	transport, upgrader, err := spdy.RoundTripperFor(kc.Config)
	if err != nil {
		return 0, nil, nil, err
	}
	dialer := spdy.NewDialer(upgrader, &http.Client{Transport: transport}, http.MethodPost, u)
	if ws, err := portforward.NewSPDYOverWebsocketDialer(u, kc.Config); err == nil {
		dialer = portforward.NewFallbackDialer(ws, dialer, func(err error) bool {
			return httpstream.IsUpgradeFailure(err) || httpstream.IsHTTPSProxyError(err)
		})
	}

	stopCh := make(chan struct{})
	readyCh := make(chan struct{})
	pf, err := portforward.NewOnAddresses(dialer, []string{"127.0.0.1"}, []string{fmt.Sprintf("0:%d", port)}, stopCh, readyCh, io.Discard, lineWriter(onErr))
	if err != nil {
		return 0, nil, nil, err
	}
	var once sync.Once
	stop := func() { once.Do(func() { close(stopCh) }) }
	done := make(chan struct{})
	errCh := make(chan error, 1)
	go func() {
		defer close(done)
		errCh <- pf.ForwardPorts()
	}()
	select {
	case <-readyCh:
	case err := <-errCh:
		if err == nil {
			err = errors.New("port-forward ended before it was ready")
		}
		return 0, nil, nil, err
	case <-time.After(30 * time.Second):
		stop()
		return 0, nil, nil, errors.New("timed out opening the port-forward")
	}
	ports, err := pf.GetPorts()
	if err != nil || len(ports) == 0 {
		stop()
		return 0, nil, nil, fmt.Errorf("port-forward has no local port: %v", err)
	}
	return int(ports[0].Local), stop, done, nil
}

// lineWriter reports the last line written, e.g. per-connection errors.
type lineWriter func(string)

func (f lineWriter) Write(p []byte) (int, error) {
	if msg := strings.TrimSpace(string(p)); msg != "" {
		f(msg)
	}
	return len(p), nil
}
