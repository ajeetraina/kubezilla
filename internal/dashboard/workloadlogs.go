package dashboard

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	// maxLogPods caps how many pods one workload log view reads from.
	maxLogPods = 20
	// maxMergedLines caps a one-shot (non-follow) merged view.
	maxMergedLines = 5000
	// maxFollowLines ends a followed stream; the UI offers to reconnect.
	maxFollowLines = 100000
)

// logLine is one line from one container, as sent to the browser.
type logLine struct {
	Pod       string    `json:"pod"`
	Container string    `json:"container"`
	Time      time.Time `json:"time,omitzero"`
	Line      string    `json:"line"`
	Error     bool      `json:"error,omitempty"`
}

// workloadSelector returns the label selector of a workload's pods.
func (s *Server) workloadSelector(ctx context.Context, resource, ns, name string) (*metav1.LabelSelector, error) {
	apps, batch := s.kc(ctx).Typed.AppsV1(), s.kc(ctx).Typed.BatchV1()
	switch resource {
	case "deployments":
		o, err := apps.Deployments(ns).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return nil, err
		}
		return o.Spec.Selector, nil
	case "statefulsets":
		o, err := apps.StatefulSets(ns).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return nil, err
		}
		return o.Spec.Selector, nil
	case "daemonsets":
		o, err := apps.DaemonSets(ns).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return nil, err
		}
		return o.Spec.Selector, nil
	case "replicasets":
		o, err := apps.ReplicaSets(ns).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return nil, err
		}
		return o.Spec.Selector, nil
	case "jobs":
		o, err := batch.Jobs(ns).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return nil, err
		}
		return o.Spec.Selector, nil
	}
	return nil, errors.New("logs are available for deployments, statefulsets, daemonsets, replicasets and jobs")
}

// handleWorkloadLogs merges the logs of every pod of a workload (capped at
// maxLogPods), each line tagged with its pod and container.
//
// With Accept: text/event-stream (EventSource) it answers as SSE: a "meta"
// event, one event per line, then "end". Otherwise it writes plain text,
// one "pod/container line" per line. follow=true keeps streaming.
func (s *Server) handleWorkloadLogs(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	q := r.URL.Query()
	resource, ns, name := r.PathValue("resource"), r.PathValue("namespace"), r.PathValue("name")
	sel, err := s.workloadSelector(ctx, resource, ns, name)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	selector, err := metav1.LabelSelectorAsSelector(sel)
	if err != nil || selector.Empty() {
		writeErr(w, http.StatusBadRequest, errors.New("the workload has no usable pod selector"))
		return
	}
	pl, err := s.kc(ctx).Typed.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{LabelSelector: selector.String()})
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	pods := pl.Items
	// Newest pods first: during a rollout those are the interesting ones.
	sort.Slice(pods, func(i, j int) bool {
		if !pods[i].CreationTimestamp.Equal(&pods[j].CreationTimestamp) {
			return pods[j].CreationTimestamp.Before(&pods[i].CreationTimestamp)
		}
		return pods[i].Name < pods[j].Name
	})
	omitted := 0
	if len(pods) > maxLogPods {
		omitted = len(pods) - maxLogPods
		pods = pods[:maxLogPods]
	}

	tail := int64(100)
	if t, err := strconv.ParseInt(q.Get("tail"), 10, 64); err == nil && t >= 0 && t <= 1000 {
		tail = t
	}
	var since *int64
	if d, err := time.ParseDuration(q.Get("since")); err == nil && d > 0 {
		secs := int64(d.Seconds())
		since = &secs
	}
	follow := q.Get("follow") == "true" || q.Get("follow") == "1"
	container := q.Get("container")

	type stream struct{ pod, container string }
	var streams []stream
	podNames := make([]string, 0, len(pods))
	for i := range pods {
		p := &pods[i]
		if p.Status.Phase == corev1.PodPending {
			continue // no logs yet
		}
		podNames = append(podNames, p.Name)
		for _, c := range p.Spec.Containers {
			if container == "" || c.Name == container {
				streams = append(streams, stream{p.Name, c.Name})
			}
		}
	}

	sse := strings.Contains(r.Header.Get("Accept"), "text/event-stream")
	var emit func(logLine) error
	var meta func(map[string]any)
	if sse {
		out := newSSE(w)
		emit = func(l logLine) error { return out.send("", l) }
		meta = func(m map[string]any) { _ = out.send("meta", m) }
		defer func() { _ = out.send("end", map[string]string{"reason": "end of logs"}) }()
	} else {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		rc := http.NewResponseController(w)
		var mu sync.Mutex
		emit = func(l logLine) error {
			mu.Lock()
			defer mu.Unlock()
			if _, err := fmt.Fprintf(w, "%s/%s %s\n", l.Pod, l.Container, l.Line); err != nil {
				return err
			}
			if follow {
				return rc.Flush()
			}
			return nil
		}
		meta = func(map[string]any) {}
	}
	meta(map[string]any{"pods": podNames, "streams": len(streams), "omittedPods": omitted, "maxPods": maxLogPods, "follow": follow})
	if len(streams) == 0 {
		return
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	lines := make(chan logLine, 256)
	var wg sync.WaitGroup
	for _, st := range streams {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.readLogStream(ctx, ns, st.pod, st.container, tail, since, follow, lines)
		}()
	}
	go func() { wg.Wait(); close(lines) }()

	if !follow {
		var all []logLine
		for l := range lines {
			all = append(all, l)
		}
		for _, l := range mergeLogLines(all, maxMergedLines) {
			if emit(l) != nil {
				return
			}
		}
		return
	}
	n := 0
	for l := range lines {
		if emit(l) != nil {
			return
		}
		if n++; n >= maxFollowLines {
			_ = emit(logLine{Line: fmt.Sprintf("— stopped after %d lines; reload to continue —", maxFollowLines), Error: true})
			return
		}
	}
}

// readLogStream reads one container's log, line by line, into out.
func (s *Server) readLogStream(ctx context.Context, ns, pod, container string, tail int64, since *int64, follow bool, out chan<- logLine) {
	opts := &corev1.PodLogOptions{Container: container, Timestamps: true, Follow: follow, TailLines: &tail, SinceSeconds: since}
	if !follow {
		limit := int64(maxLogBytes)
		opts.LimitBytes = &limit
	}
	send := func(l logLine) bool {
		select {
		case out <- l:
			return true
		case <-ctx.Done():
			return false
		}
	}
	rc, err := s.kc(ctx).Typed.CoreV1().Pods(ns).GetLogs(pod, opts).Stream(ctx)
	if err != nil {
		send(logLine{Pod: pod, Container: container, Line: "cannot read logs: " + err.Error(), Error: true})
		return
	}
	defer rc.Close()
	sc := bufio.NewScanner(rc)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		ts, text := splitTimestamp(sc.Text())
		if !send(logLine{Pod: pod, Container: container, Time: ts, Line: text}) {
			return
		}
	}
}

// splitTimestamp separates the RFC3339 prefix the kubelet adds when
// timestamps=true from the log text.
func splitTimestamp(line string) (time.Time, string) {
	head, rest, ok := strings.Cut(line, " ")
	if !ok {
		head, rest = line, ""
	}
	if t, err := time.Parse(time.RFC3339Nano, head); err == nil {
		return t, rest
	}
	return time.Time{}, line
}

// mergeLogLines interleaves lines from many containers by time (stable, so
// each container keeps its own order) and keeps the newest max lines.
func mergeLogLines(lines []logLine, max int) []logLine {
	// Lines without a timestamp (errors) sort first.
	sort.SliceStable(lines, func(i, j int) bool { return lines[i].Time.Before(lines[j].Time) })
	if len(lines) > max {
		lines = lines[len(lines)-max:]
	}
	return lines
}
