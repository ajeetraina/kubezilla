package analyzer

import (
	"context"
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// ReasonImageRisk is the Reason of every ImageAnalyzer finding.
const ReasonImageRisk = "ImageRisk"

// SignatureVerifier checks whether an image carries a valid signature. It
// returns ok=false with a short, human-readable reason when it does not.
type SignatureVerifier interface {
	Verify(ctx context.Context, image string) (ok bool, reason string)
}

// ImageAnalyzer flags risky images and container security settings on
// Deployments, StatefulSets, DaemonSets and bare Pods: mutable or implicit
// :latest tags, images not pinned by digest, containers that may run as root
// or escalate privileges, and (optionally) images without a valid signature.
//
// It emits at most one finding per container, listing every issue, so a
// typical workload produces one line rather than five.
type ImageAnalyzer struct {
	// Signatures, when set, verifies each distinct image once. Nil keeps the
	// analyzer fully offline.
	Signatures SignatureVerifier
}

func (ImageAnalyzer) Name() string { return "image" }

// systemNamespaces are skipped in all-namespaces scans: their images are the
// platform's, not the user's, and would drown out the findings that matter.
var systemNamespaces = map[string]bool{"kube-system": true, "kube-public": true, "kube-node-lease": true}

func (a ImageAnalyzer) Analyze(ctx context.Context, client kubernetes.Interface, scope Scope) ([]Finding, error) {
	type workload struct {
		ref  ResourceRef
		spec *corev1.PodSpec
	}
	var items []workload
	var firstErr error
	keep := func(ns string) bool { return scope.Namespace != "" || !systemNamespaces[ns] }

	apps := client.AppsV1()
	if l, err := apps.Deployments(scope.Namespace).List(ctx, metav1.ListOptions{}); err != nil {
		firstErr = fmt.Errorf("list deployments: %w", err)
	} else {
		for i := range l.Items {
			if d := &l.Items[i]; keep(d.Namespace) {
				items = append(items, workload{ResourceRef{Kind: "Deployment", Namespace: d.Namespace, Name: d.Name}, &d.Spec.Template.Spec})
			}
		}
	}
	if l, err := apps.StatefulSets(scope.Namespace).List(ctx, metav1.ListOptions{}); err != nil {
		if firstErr == nil {
			firstErr = fmt.Errorf("list statefulsets: %w", err)
		}
	} else {
		for i := range l.Items {
			if s := &l.Items[i]; keep(s.Namespace) {
				items = append(items, workload{ResourceRef{Kind: "StatefulSet", Namespace: s.Namespace, Name: s.Name}, &s.Spec.Template.Spec})
			}
		}
	}
	if l, err := apps.DaemonSets(scope.Namespace).List(ctx, metav1.ListOptions{}); err != nil {
		if firstErr == nil {
			firstErr = fmt.Errorf("list daemonsets: %w", err)
		}
	} else {
		for i := range l.Items {
			if d := &l.Items[i]; keep(d.Namespace) {
				items = append(items, workload{ResourceRef{Kind: "DaemonSet", Namespace: d.Namespace, Name: d.Name}, &d.Spec.Template.Spec})
			}
		}
	}
	// Only bare pods: pods owned by a controller are reported once, on it.
	if l, err := client.CoreV1().Pods(scope.Namespace).List(ctx, metav1.ListOptions{}); err != nil {
		if firstErr == nil {
			firstErr = fmt.Errorf("list pods: %w", err)
		}
	} else {
		for i := range l.Items {
			if p := &l.Items[i]; keep(p.Namespace) && metav1.GetControllerOf(p) == nil {
				items = append(items, workload{ResourceRef{Kind: "Pod", Namespace: p.Namespace, Name: p.Name}, &p.Spec})
			}
		}
	}

	verified := map[string]string{} // image → reason it failed ("" = signed)
	var findings []Finding
	for _, w := range items {
		containers := append(append([]corev1.Container{}, w.spec.InitContainers...), w.spec.Containers...)
		for i := range containers {
			c := &containers[i]
			issues, sev := imageIssues(c, w.spec.SecurityContext)
			if a.Signatures != nil {
				why, seen := verified[c.Image]
				if !seen {
					if ok, reason := a.Signatures.Verify(ctx, c.Image); !ok {
						why = "no verifiable signature"
						if reason != "" {
							why += " (" + reason + ")"
						}
					}
					verified[c.Image] = why
				}
				if why != "" {
					issues = append(issues, why)
					sev = maxSeverity(sev, SeverityWarning)
				}
			}
			if len(issues) == 0 {
				continue
			}
			findings = append(findings, Finding{
				Resource: w.ref,
				Severity: sev,
				Reason:   ReasonImageRisk,
				Message:  fmt.Sprintf("container %q (%s): %s", c.Name, c.Image, strings.Join(issues, "; ")),
				Details: map[string]string{
					"container": c.Name,
					"image":     c.Image,
					"issues":    strings.Join(issues, "; "),
				},
			})
		}
	}
	return findings, firstErr
}

// imageIssues lists a container's image and security-context risks with the
// highest severity among them.
func imageIssues(c *corev1.Container, pod *corev1.PodSecurityContext) ([]string, Severity) {
	var issues []string
	sev := SeverityInfo
	warn := func(s string) { issues = append(issues, s); sev = maxSeverity(sev, SeverityWarning) }
	info := func(s string) { issues = append(issues, s) }

	tag, digest := ParseImage(c.Image)
	switch {
	case digest != "":
	case tag == "":
		warn("no tag (implicitly :latest)")
	case tag == "latest":
		warn("uses the mutable :latest tag")
	}
	if digest == "" {
		info("not pinned by digest")
		if c.ImagePullPolicy == corev1.PullAlways {
			info("imagePullPolicy Always with a mutable tag: each restart may run a different image")
		}
	}

	if mayRunAsRoot(c.SecurityContext, pod) {
		warn("may run as root (set runAsNonRoot or a non-zero runAsUser)")
	}
	sc := c.SecurityContext
	if sc != nil && sc.Privileged != nil && *sc.Privileged {
		warn("runs privileged")
	}
	if sc == nil || sc.AllowPrivilegeEscalation == nil || *sc.AllowPrivilegeEscalation {
		warn("allowPrivilegeEscalation is not false")
	}
	return issues, sev
}

// mayRunAsRoot reports whether nothing in the container or pod security
// context rules out UID 0. Container settings override pod settings.
func mayRunAsRoot(c *corev1.SecurityContext, pod *corev1.PodSecurityContext) bool {
	var nonRoot *bool
	var user *int64
	if pod != nil {
		nonRoot, user = pod.RunAsNonRoot, pod.RunAsUser
	}
	if c != nil {
		if c.RunAsNonRoot != nil {
			nonRoot = c.RunAsNonRoot
		}
		if c.RunAsUser != nil {
			user = c.RunAsUser
		}
	}
	if user != nil {
		return *user == 0
	}
	return nonRoot == nil || !*nonRoot
}

// ParseImage splits an image reference into its tag ("" if none) and digest
// ("" if not pinned). A registry port (localhost:5000/app) is not a tag.
func ParseImage(image string) (tag, digest string) {
	if i := strings.Index(image, "@"); i >= 0 {
		image, digest = image[:i], image[i+1:]
	}
	if i := strings.LastIndex(image, ":"); i > strings.LastIndex(image, "/") {
		tag = image[i+1:]
	}
	return tag, digest
}

func maxSeverity(a, b Severity) Severity {
	rank := map[Severity]int{SeverityInfo: 1, SeverityWarning: 2, SeverityCritical: 3}
	if rank[b] > rank[a] {
		return b
	}
	return a
}
