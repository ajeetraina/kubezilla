package remediation

import (
	"encoding/json"
	"fmt"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

// ProbePortMismatch is a deterministic remediation strategy: it looks for a
// container whose liveness or readiness probe targets a port the container
// does not expose, while the container exposes exactly one port. That is the
// classic "probe hits 8080, app listens on 3000" misconfiguration that kills
// healthy pods into CrashLoopBackOff.
//
// It returns a typed, validated Plan that re-points the probe at the exposed
// port, with a rollback that restores the original port. ok is false when the
// Deployment does not match the pattern.
func ProbePortMismatch(dep *appsv1.Deployment) (plan *Plan, ok bool) {
	for _, c := range dep.Spec.Template.Spec.Containers {
		if len(c.Ports) != 1 {
			continue
		}
		want := c.Ports[0]
		fix := map[string]interface{}{}
		undo := map[string]interface{}{}
		var explain []string

		for _, p := range []struct {
			field string
			probe *corev1.Probe
		}{{"livenessProbe", c.LivenessProbe}, {"readinessProbe", c.ReadinessProbe}} {
			port, handler, bad := probeTarget(p.probe, want)
			if !bad {
				continue
			}
			fix[p.field] = map[string]interface{}{handler: map[string]interface{}{"port": intstr.FromInt32(want.ContainerPort)}}
			undo[p.field] = map[string]interface{}{handler: map[string]interface{}{"port": port}}
			explain = append(explain, fmt.Sprintf("%s %s → %d", p.field, port.String(), want.ContainerPort))
		}
		if len(fix) == 0 {
			continue
		}

		target := Target{Group: "apps", Version: "v1", Resource: "deployments", Namespace: dep.Namespace, Name: dep.Name}
		rbac := RBAC{APIGroup: "apps", Resource: "deployments", ResourceNames: []string{dep.Name}, Verbs: []string{"get", "patch"}}
		rollback := &Action{
			Type:    ActionPatch,
			Target:  target,
			Patch:   containerPatch(c.Name, undo),
			RBAC:    rbac,
			Explain: fmt.Sprintf("restore the original probe port(s) on container %q", c.Name),
		}
		p := &Plan{
			Summary: fmt.Sprintf("Re-point %s probe(s) on deployment %s/%s at port %d", c.Name, dep.Namespace, dep.Name, want.ContainerPort),
			RootCause: fmt.Sprintf("container %q listens on port %d, but its probe checks a port it does not expose (%s), so the kubelet keeps killing a healthy container",
				c.Name, want.ContainerPort, joinExplain(explain)),
			Confidence: 0.95,
			Risk:       RiskLow,
			Actions: []Action{{
				Type:     ActionPatch,
				Target:   target,
				Patch:    containerPatch(c.Name, fix),
				RBAC:     rbac,
				Rollback: rollback,
				Explain:  fmt.Sprintf("patch container %q: %s", c.Name, joinExplain(explain)),
			}},
			Verify: Verify{Kind: "RolloutHealthy", Target: target, TimeoutSeconds: 180},
		}
		if err := p.Validate(); err != nil {
			return nil, false
		}
		return p, true
	}
	return nil, false
}

// probeTarget reports the probe's port and handler ("httpGet" / "tcpSocket")
// and whether it misses the container's single exposed port.
func probeTarget(p *corev1.Probe, exposed corev1.ContainerPort) (intstr.IntOrString, string, bool) {
	if p == nil {
		return intstr.IntOrString{}, "", false
	}
	var port intstr.IntOrString
	var handler string
	switch {
	case p.HTTPGet != nil:
		port, handler = p.HTTPGet.Port, "httpGet"
	case p.TCPSocket != nil:
		port, handler = p.TCPSocket.Port, "tcpSocket"
	default:
		return intstr.IntOrString{}, "", false
	}
	if port.Type == intstr.String {
		return port, handler, port.StrVal != exposed.Name
	}
	return port, handler, port.IntVal != exposed.ContainerPort
}

// containerPatch renders a strategic-merge patch for one container of a pod
// template; containers merge by name.
func containerPatch(container string, fields map[string]interface{}) string {
	c := map[string]interface{}{"name": container}
	for k, v := range fields {
		c[k] = v
	}
	body := map[string]interface{}{"spec": map[string]interface{}{"template": map[string]interface{}{
		"spec": map[string]interface{}{"containers": []interface{}{c}},
	}}}
	b, _ := json.Marshal(body)
	return string(b)
}

func joinExplain(parts []string) string {
	out := ""
	for i, p := range parts {
		if i > 0 {
			out += ", "
		}
		out += p
	}
	return out
}
