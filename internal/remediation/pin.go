package remediation

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/ajeetraina/kubezilla/internal/analyzer"
)

// PinImageDigest is a hygiene fix for a healthy Deployment whose containers
// run a mutable tag: it pins each tag to the digest the ready pods of the
// current ReplicaSet already run (from their status imageID), so nothing that
// runs changes, but a re-pushed tag can no longer slip in. It needs no
// registry access. A container is pinned only when every ready pod reports
// the same digest for it.
func PinImageDigest(w *Workload) (*Plan, bool) {
	d := w.Deployment
	if !rolloutComplete(d) || len(w.ReplicaSets) == 0 {
		return nil, false
	}
	current := &w.ReplicaSets[0]

	type pin struct{ container, from, to string }
	var pins []pin
	for _, c := range d.Spec.Template.Spec.Containers {
		if _, digest := analyzer.ParseImage(c.Image); digest != "" {
			continue
		}
		if rsImage(current, c.Name) != c.Image {
			continue // the newest ReplicaSet is not on this spec yet
		}
		digest, ok := runningDigest(w.Pods, current.UID, c.Name, c.Image)
		if !ok {
			continue
		}
		pins = append(pins, pin{c.Name, c.Image, c.Image + "@" + digest})
	}
	if len(pins) == 0 {
		return nil, false
	}

	fix, undo := map[string]map[string]interface{}{}, map[string]map[string]interface{}{}
	var names, explain, restore []string
	for _, p := range pins {
		fix[p.container] = map[string]interface{}{"image": p.to}
		undo[p.container] = map[string]interface{}{"image": p.from}
		names = append(names, fmt.Sprintf("%q", p.container))
		explain = append(explain, fmt.Sprintf("set container %q image %s → %s", p.container, p.from, p.to))
		restore = append(restore, fmt.Sprintf("%q → %s", p.container, p.from))
	}
	target, rbac := deploymentTarget(d)
	return validated(&Plan{
		Summary: fmt.Sprintf("Pin the image of container %s in %s/%s to the digest it is running", strings.Join(names, ", "), d.Namespace, d.Name),
		RootCause: fmt.Sprintf("%s by a mutable tag, so a re-pushed tag or a node pulling later can run different code than what was tested; "+
			"pinning to the digest every ready pod already runs makes the rollout reproducible without changing what runs", joinPins(pins, func(p pin) string { return fmt.Sprintf("%q runs %s", p.container, p.from) })),
		Confidence: 0.9,
		Risk:       RiskLow,
		Actions: []Action{{
			Type: ActionPatch, Target: target, RBAC: rbac,
			Patch:   containersPatch(fix),
			Explain: strings.Join(explain, "; "),
			Rollback: &Action{Type: ActionPatch, Target: target, RBAC: rbac,
				Patch:   containersPatch(undo),
				Explain: "restore the original image(s): " + strings.Join(restore, ", ")},
		}},
		Verify: Verify{Kind: "RolloutHealthy", Target: target, TimeoutSeconds: 180},
	})
}

func joinPins[T any](items []T, f func(T) string) string {
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = f(it)
	}
	s := strings.Join(out, ", ")
	if len(items) == 1 {
		return "container " + s
	}
	return "containers " + s
}

// rolloutComplete reports whether every desired replica is updated and
// available: pinning is only offered for a Deployment that is already healthy.
func rolloutComplete(d *appsv1.Deployment) bool {
	want := int32(1)
	if d.Spec.Replicas != nil {
		want = *d.Spec.Replicas
	}
	st := d.Status
	return want > 0 && st.ObservedGeneration >= d.Generation &&
		st.UpdatedReplicas == want && st.AvailableReplicas == want && st.Replicas == want
}

// runningDigest returns the single sha256 digest that container runs in every
// ready pod of the ReplicaSet rs, or false if any ready pod disagrees, runs a
// different image, or reports no repository digest.
func runningDigest(pods []corev1.Pod, rs types.UID, container, image string) (string, bool) {
	digest := ""
	for i := range pods {
		p := &pods[i]
		if p.DeletionTimestamp != nil || !ownedBy(p, rs) || !podReady(p) {
			continue
		}
		var cs *corev1.ContainerStatus
		for j := range p.Status.ContainerStatuses {
			if p.Status.ContainerStatuses[j].Name == container {
				cs = &p.Status.ContainerStatuses[j]
			}
		}
		if cs == nil || !cs.Ready || (cs.Image != image && !imageMatches(cs.Image, image)) {
			return "", false
		}
		at := strings.LastIndex(cs.ImageID, "@sha256:")
		if at < 0 {
			return "", false // e.g. an image loaded locally, with no repo digest
		}
		got := cs.ImageID[at+1:]
		if len(got) != len("sha256:")+64 || (digest != "" && got != digest) {
			return "", false
		}
		digest = got
	}
	return digest, digest != ""
}

func ownedBy(p *corev1.Pod, uid types.UID) bool {
	for _, ref := range p.OwnerReferences {
		if ref.Controller != nil && *ref.Controller && ref.UID == uid {
			return true
		}
	}
	return false
}

// containersPatch is containerPatch for several containers at once.
func containersPatch(fields map[string]map[string]interface{}) string {
	names := make([]string, 0, len(fields))
	for n := range fields {
		names = append(names, n)
	}
	sort.Strings(names)
	list := make([]interface{}, 0, len(names))
	for _, n := range names {
		c := map[string]interface{}{"name": n}
		for k, v := range fields[n] {
			c[k] = v
		}
		list = append(list, c)
	}
	b, _ := json.Marshal(map[string]interface{}{"spec": map[string]interface{}{"template": map[string]interface{}{
		"spec": map[string]interface{}{"containers": list},
	}}})
	return string(b)
}
