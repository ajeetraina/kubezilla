package analyzer

import (
	"context"
	"errors"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
)

func ptr[T any](v T) *T { return &v }

const digest = "sha256:0000000000000000000000000000000000000000000000000000000000000001"

func TestParseImage(t *testing.T) {
	for _, tc := range []struct{ in, tag, digest string }{
		{"nginx", "", ""},
		{"nginx:1.27", "1.27", ""},
		{"localhost:5000/app", "", ""},
		{"localhost:5000/app:v2", "v2", ""},
		{"ghcr.io/org/app:v1@" + digest, "v1", digest},
		{"nginx@" + digest, "", digest},
	} {
		tag, dg := ParseImage(tc.in)
		if tag != tc.tag || dg != tc.digest {
			t.Errorf("ParseImage(%q) = %q, %q; want %q, %q", tc.in, tag, dg, tc.tag, tc.digest)
		}
	}
}

func TestImageIssues(t *testing.T) {
	hardened := &corev1.SecurityContext{RunAsNonRoot: ptr(true), AllowPrivilegeEscalation: ptr(false)}
	for _, tc := range []struct {
		name   string
		c      corev1.Container
		pod    *corev1.PodSecurityContext
		sev    Severity
		want   []string
		reject []string
	}{
		{name: "hardened and pinned", c: corev1.Container{Image: "nginx:1.27@" + digest, SecurityContext: hardened}},
		{name: "hardened, tag only", c: corev1.Container{Image: "nginx:1.27", SecurityContext: hardened},
			sev: SeverityInfo, want: []string{"not pinned by digest"}, reject: []string{"root", "latest"}},
		{name: "latest + Always", c: corev1.Container{Image: "nginx:latest", ImagePullPolicy: corev1.PullAlways, SecurityContext: hardened},
			sev: SeverityWarning, want: []string{":latest", "imagePullPolicy Always"}},
		{name: "no tag", c: corev1.Container{Image: "nginx", SecurityContext: hardened},
			sev: SeverityWarning, want: []string{"no tag"}},
		{name: "defaults", c: corev1.Container{Image: "nginx:1.27"},
			sev: SeverityWarning, want: []string{"may run as root", "allowPrivilegeEscalation"}},
		{name: "pod-level non-root", c: corev1.Container{Image: "nginx:1.27@" + digest, SecurityContext: &corev1.SecurityContext{AllowPrivilegeEscalation: ptr(false)}},
			pod: &corev1.PodSecurityContext{RunAsUser: ptr(int64(1000))}},
		{name: "container overrides pod to root", c: corev1.Container{Image: "nginx:1.27@" + digest,
			SecurityContext: &corev1.SecurityContext{RunAsUser: ptr(int64(0)), AllowPrivilegeEscalation: ptr(false)}},
			pod: &corev1.PodSecurityContext{RunAsNonRoot: ptr(true)}, sev: SeverityWarning, want: []string{"may run as root"}},
		{name: "privileged", c: corev1.Container{Image: "nginx:1.27@" + digest,
			SecurityContext: &corev1.SecurityContext{RunAsNonRoot: ptr(true), Privileged: ptr(true), AllowPrivilegeEscalation: ptr(false)}},
			sev: SeverityWarning, want: []string{"privileged"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issues, sev := imageIssues(&tc.c, tc.pod)
			joined := strings.Join(issues, "; ")
			if tc.want == nil && len(issues) != 0 {
				t.Fatalf("want no issues, got %q", joined)
			}
			if tc.want != nil && sev != tc.sev {
				t.Errorf("severity = %s, want %s (%s)", sev, tc.sev, joined)
			}
			for _, w := range tc.want {
				if !strings.Contains(joined, w) {
					t.Errorf("missing %q in %q", w, joined)
				}
			}
			for _, r := range tc.reject {
				if strings.Contains(joined, r) {
					t.Errorf("unexpected %q in %q", r, joined)
				}
			}
		})
	}
}

type fakeVerifier struct {
	signed map[string]bool
	calls  int
}

func (f *fakeVerifier) Verify(_ context.Context, image string) (bool, string) {
	f.calls++
	if f.signed[image] {
		return true, ""
	}
	return false, "no matching signatures"
}

func TestImageAnalyzer(t *testing.T) {
	ctrl := true
	tmpl := func(cs ...corev1.Container) corev1.PodTemplateSpec {
		return corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: cs}}
	}
	objs := []runtime.Object{
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "web"},
			Spec: appsv1.DeploymentSpec{Template: tmpl(
				corev1.Container{Name: "web", Image: "nginx:1.27"},
				corev1.Container{Name: "sidecar", Image: "nginx:1.27"})}},
		&appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "db"},
			Spec: appsv1.StatefulSetSpec{Template: tmpl(corev1.Container{Name: "db", Image: "postgres"})}},
		&appsv1.DaemonSet{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "agent"},
			Spec: appsv1.DaemonSetSpec{Template: tmpl(corev1.Container{Name: "agent", Image: "agent:v1"})}},
		// Owned pod: reported on its controller, not again here.
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "web-abc",
			OwnerReferences: []metav1.OwnerReference{{Kind: "ReplicaSet", Name: "web-1", Controller: &ctrl}}},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "web", Image: "nginx:1.27"}}}},
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "debug"},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "sh", Image: "busybox:latest"}}}},
		// System namespaces are skipped in all-namespaces scans.
		&appsv1.DaemonSet{ObjectMeta: metav1.ObjectMeta{Namespace: "kube-system", Name: "kube-proxy"},
			Spec: appsv1.DaemonSetSpec{Template: tmpl(corev1.Container{Name: "kube-proxy", Image: "kube-proxy:v1.30"})}},
	}
	c := fake.NewSimpleClientset(objs...)

	got, err := ImageAnalyzer{}.Analyze(context.Background(), c, Scope{})
	if err != nil {
		t.Fatal(err)
	}
	byRef := map[string]Finding{}
	for _, f := range got {
		if f.Reason != ReasonImageRisk {
			t.Errorf("reason = %q", f.Reason)
		}
		byRef[f.Resource.String()+"/"+f.Details["container"]] = f
	}
	for _, want := range []string{"Deployment shop/web/web", "Deployment shop/web/sidecar", "StatefulSet shop/db/db", "DaemonSet shop/agent/agent", "Pod shop/debug/sh"} {
		if _, ok := byRef[want]; !ok {
			t.Errorf("missing finding for %s; got %v", want, keys(byRef))
		}
	}
	if len(got) != 5 {
		t.Errorf("want exactly one finding per container (5), got %d: %v", len(got), keys(byRef))
	}
	if f := byRef["Pod shop/debug/sh"]; f.Severity != SeverityWarning || !strings.Contains(f.Message, ":latest") {
		t.Errorf("bare pod on :latest: %+v", f)
	}

	// Explicit kube-system scope is honored.
	if sys, _ := (ImageAnalyzer{}).Analyze(context.Background(), c, Scope{Namespace: "kube-system"}); len(sys) != 1 {
		t.Errorf("explicit kube-system scan: want 1 finding, got %d", len(sys))
	}

	// Signature checks run once per distinct image and add a warning.
	v := &fakeVerifier{signed: map[string]bool{"agent:v1": true}}
	got, _ = ImageAnalyzer{Signatures: v}.Analyze(context.Background(), c, Scope{Namespace: "shop"})
	if v.calls != 4 {
		t.Errorf("want one verification per distinct image (4), got %d", v.calls)
	}
	for _, f := range got {
		unsigned := strings.Contains(f.Message, "no verifiable signature")
		if f.Details["image"] == "agent:v1" && unsigned {
			t.Errorf("signed image flagged: %s", f.Message)
		}
		if f.Details["image"] != "agent:v1" && !unsigned {
			t.Errorf("unsigned image not flagged: %s", f.Message)
		}
	}
}

func keys(m map[string]Finding) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestCosignVerifier(t *testing.T) {
	v := &CosignVerifier{bin: "cosign"}
	args := strings.Join(v.Args("nginx:1.27"), " ")
	if !strings.Contains(args, "--certificate-identity-regexp .*") || !strings.HasSuffix(args, "-- nginx:1.27") {
		t.Errorf("keyless args: %s", args)
	}
	v.Key = "cosign.pub"
	if args := strings.Join(v.Args("nginx:1.27"), " "); !strings.Contains(args, "--key cosign.pub") || strings.Contains(args, "identity") {
		t.Errorf("key args: %s", args)
	}

	v.run = func(context.Context, string, ...string) (string, error) {
		return "Generating ephemeral keys...\nError: error during command execution: no matching signatures: none found\n", errors.New("exit 1")
	}
	if ok, why := v.Verify(context.Background(), "nginx:1.27"); ok || why != "no matching signatures: none found" {
		t.Errorf("unsigned: ok=%v why=%q", ok, why)
	}
	v.run = func(context.Context, string, ...string) (string, error) { return "", nil }
	if ok, _ := v.Verify(context.Background(), "nginx:1.27"); !ok {
		t.Error("signed image should verify")
	}
}
