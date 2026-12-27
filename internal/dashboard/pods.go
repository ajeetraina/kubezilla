package dashboard

import (
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
)

// PodRow is the dashboard's summary of one Pod.
type PodRow struct {
	Namespace  string    `json:"namespace"`
	Name       string    `json:"name"`
	Phase      string    `json:"phase"`
	Status     string    `json:"status"`
	Ready      string    `json:"ready"`
	Restarts   int32     `json:"restarts"`
	Node       string    `json:"node,omitempty"`
	Created    time.Time `json:"created"`
	Containers []string  `json:"containers"`
	// Sandbox is set when the pod belongs to an Agent Sandbox.
	Sandbox    string `json:"sandbox,omitempty"`
	Isolation  string `json:"isolation"`
	Privileged bool   `json:"privileged"`
	// Health is a coarse bucket the UI colors by: ok, warn, bad, done.
	Health string `json:"health"`
}

func podRow(p *corev1.Pod) PodRow {
	row := PodRow{
		Namespace: p.Namespace,
		Name:      p.Name,
		Phase:     string(p.Status.Phase),
		Node:      p.Spec.NodeName,
		Created:   p.CreationTimestamp.Time,
	}
	for _, c := range p.Spec.Containers {
		row.Containers = append(row.Containers, c.Name)
	}
	for _, ref := range p.OwnerReferences {
		if ref.Kind == "Sandbox" {
			row.Sandbox = ref.Name
		}
	}
	row.Isolation, row.Privileged = isolationOf(&p.Spec)

	ready := 0
	for _, cs := range p.Status.ContainerStatuses {
		if cs.Ready {
			ready++
		}
		row.Restarts += cs.RestartCount
	}
	row.Ready = strconv.Itoa(ready) + "/" + strconv.Itoa(len(p.Spec.Containers))
	row.Status = podStatus(p)
	row.Health = podHealth(p, row.Status)
	return row
}

// podStatus mirrors the STATUS column of `kubectl get pods`: the most
// specific waiting/terminated reason wins over the bare phase.
func podStatus(p *corev1.Pod) string {
	if p.DeletionTimestamp != nil {
		return "Terminating"
	}
	for _, cs := range p.Status.InitContainerStatuses {
		if w := cs.State.Waiting; w != nil && w.Reason != "" && w.Reason != "PodInitializing" {
			return "Init:" + w.Reason
		}
	}
	for _, cs := range p.Status.ContainerStatuses {
		if w := cs.State.Waiting; w != nil && w.Reason != "" {
			return w.Reason
		}
		if t := cs.State.Terminated; t != nil && t.Reason != "" && p.Status.Phase != corev1.PodSucceeded {
			return t.Reason
		}
	}
	if p.Status.Reason != "" {
		return p.Status.Reason
	}
	if p.Status.Phase == "" {
		return "Unknown"
	}
	return string(p.Status.Phase)
}

func podHealth(p *corev1.Pod, status string) string {
	switch p.Status.Phase {
	case corev1.PodSucceeded:
		return "done"
	case corev1.PodFailed:
		return "bad"
	}
	switch {
	case strings.Contains(status, "BackOff"), strings.Contains(status, "Err"),
		status == "OOMKilled", status == "Error", status == "Evicted":
		return "bad"
	case p.Status.Phase == corev1.PodRunning && status == "Running":
		for _, cs := range p.Status.ContainerStatuses {
			if !cs.Ready {
				return "warn"
			}
		}
		return "ok"
	default:
		return "warn"
	}
}

// isolationOf describes how strongly a pod is isolated from its node, and
// whether any container runs privileged.
func isolationOf(spec *corev1.PodSpec) (string, bool) {
	privileged := false
	for _, c := range append(append([]corev1.Container{}, spec.InitContainers...), spec.Containers...) {
		if c.SecurityContext != nil && c.SecurityContext.Privileged != nil && *c.SecurityContext.Privileged {
			privileged = true
		}
	}
	if rc := spec.RuntimeClassName; rc != nil && *rc != "" {
		n := strings.ToLower(*rc)
		switch {
		case strings.Contains(n, "gvisor"), strings.Contains(n, "runsc"):
			return "gVisor", privileged
		case strings.Contains(n, "kata"):
			return "Kata microVM", privileged
		default:
			return *rc, privileged
		}
	}
	for _, v := range spec.Volumes {
		if v.HostPath != nil && v.HostPath.Path == "/dev/kvm" {
			return "KVM microVMs", privileged
		}
	}
	return "runc", privileged
}
