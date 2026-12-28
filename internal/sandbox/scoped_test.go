package sandbox

import (
	"context"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestSweepStaleRemovesOnlyOldKubeZillaIdentities(t *testing.T) {
	labels := map[string]string{"app.kubernetes.io/managed-by": "kubezilla", "kubezilla.dev/purpose": "remediation"}
	meta := func(name string, age time.Duration, l map[string]string) metav1.ObjectMeta {
		return metav1.ObjectMeta{Name: name, Namespace: "shop", Labels: l, CreationTimestamp: metav1.NewTime(time.Now().Add(-age))}
	}
	old, fresh, other := meta("kz-exec-old", time.Hour, labels), meta("kz-exec-new", time.Minute, labels), meta("app-sa", time.Hour, nil)
	c := fake.NewSimpleClientset(
		&corev1.ServiceAccount{ObjectMeta: old}, &rbacv1.Role{ObjectMeta: old}, &rbacv1.RoleBinding{ObjectMeta: old},
		&corev1.ServiceAccount{ObjectMeta: fresh}, &corev1.ServiceAccount{ObjectMeta: other},
	)
	if n := SweepStale(context.Background(), c, "shop"); n != 1 {
		t.Fatalf("want 1 identity swept, got %d", n)
	}
	sas, _ := c.CoreV1().ServiceAccounts("shop").List(context.Background(), metav1.ListOptions{})
	left := map[string]bool{}
	for _, sa := range sas.Items {
		left[sa.Name] = true
	}
	if left["kz-exec-old"] || !left["kz-exec-new"] || !left["app-sa"] {
		t.Errorf("wrong ServiceAccounts left: %v", left)
	}
	if roles, _ := c.RbacV1().Roles("shop").List(context.Background(), metav1.ListOptions{}); len(roles.Items) != 0 {
		t.Errorf("stale Role not removed")
	}
}
