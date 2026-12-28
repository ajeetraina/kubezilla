package sandbox

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/ajeetraina/kubezilla/internal/remediation"

	authv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

// minTokenTTL is the shortest expiry the API server accepts for a TokenRequest.
const minTokenTTL = 10 * time.Minute

// ScopedCredentials is an ephemeral identity that can do exactly what a plan
// declared in its RBAC — nothing more — and expires on its own.
type ScopedCredentials struct {
	ServiceAccount string
	// Username is the Kubernetes username the token authenticates as.
	Username  string
	Namespace string
	ExpiresAt time.Time
	// Config authenticates only with the scoped token: the caller's own
	// client certificates and tokens are stripped.
	Config *rest.Config

	client kubernetes.Interface
}

// MintScoped creates a throwaway ServiceAccount bound to a Role holding only
// the given rules, and issues a short-lived token for it. Call Revoke when the
// plan is done: deleting the ServiceAccount invalidates the token at once.
func MintScoped(ctx context.Context, client kubernetes.Interface, base *rest.Config, namespace string, rules []remediation.RBAC, ttl time.Duration) (*ScopedCredentials, error) {
	return mintScoped(ctx, client, base, namespace, rules, ttl, nil)
}

// mintScoped is MintScoped with extra labels (e.g. the plan ID) on the
// ServiceAccount, Role and RoleBinding.
func mintScoped(ctx context.Context, client kubernetes.Interface, base *rest.Config, namespace string, rules []remediation.RBAC, ttl time.Duration, extra map[string]string) (*ScopedCredentials, error) {
	if len(rules) == 0 {
		return nil, errors.New("no RBAC rules to scope to")
	}
	if ttl < minTokenTTL {
		ttl = minTokenTTL
	}
	suffix := make([]byte, 3)
	if _, err := rand.Read(suffix); err != nil {
		return nil, err
	}
	name := "kz-exec-" + hex.EncodeToString(suffix)
	meta := metav1.ObjectMeta{Name: name, Namespace: namespace, Labels: map[string]string{
		"app.kubernetes.io/managed-by": "kubezilla",
		"kubezilla.dev/purpose":        "remediation",
	}}
	for k, v := range extra {
		if _, reserved := meta.Labels[k]; !reserved && v != "" {
			meta.Labels[k] = v
		}
	}

	s := &ScopedCredentials{ServiceAccount: name, Namespace: namespace, client: client,
		Username: "system:serviceaccount:" + namespace + ":" + name}
	fail := func(err error) (*ScopedCredentials, error) {
		_ = s.Revoke(context.Background())
		return nil, err
	}

	if _, err := client.CoreV1().ServiceAccounts(namespace).Create(ctx, &corev1.ServiceAccount{ObjectMeta: meta}, metav1.CreateOptions{}); err != nil {
		return nil, fmt.Errorf("create ServiceAccount: %w", err)
	}
	role := &rbacv1.Role{ObjectMeta: meta}
	for _, r := range rules {
		role.Rules = append(role.Rules, rbacv1.PolicyRule{
			APIGroups: []string{r.APIGroup}, Resources: []string{r.Resource},
			ResourceNames: r.ResourceNames, Verbs: r.Verbs,
		})
	}
	if _, err := client.RbacV1().Roles(namespace).Create(ctx, role, metav1.CreateOptions{}); err != nil {
		return fail(fmt.Errorf("create Role: %w", err))
	}
	binding := &rbacv1.RoleBinding{
		ObjectMeta: meta,
		RoleRef:    rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "Role", Name: name},
		Subjects:   []rbacv1.Subject{{Kind: "ServiceAccount", Name: name, Namespace: namespace}},
	}
	if _, err := client.RbacV1().RoleBindings(namespace).Create(ctx, binding, metav1.CreateOptions{}); err != nil {
		return fail(fmt.Errorf("create RoleBinding: %w", err))
	}

	secs := int64(ttl.Seconds())
	tr, err := client.CoreV1().ServiceAccounts(namespace).CreateToken(ctx, name,
		&authv1.TokenRequest{Spec: authv1.TokenRequestSpec{ExpirationSeconds: &secs}}, metav1.CreateOptions{})
	if err != nil {
		return fail(fmt.Errorf("request token: %w", err))
	}

	cfg := rest.AnonymousClientConfig(base)
	cfg.BearerToken = tr.Status.Token
	s.Config = cfg
	s.ExpiresAt = tr.Status.ExpirationTimestamp.Time
	return s, nil
}

// Revoke deletes the ServiceAccount, Role and RoleBinding. It is safe to call
// more than once.
func (s *ScopedCredentials) Revoke(ctx context.Context) error {
	var errs []error
	ignore := func(err error) {
		if err != nil && !apierrors.IsNotFound(err) {
			errs = append(errs, err)
		}
	}
	ignore(s.client.RbacV1().RoleBindings(s.Namespace).Delete(ctx, s.ServiceAccount, metav1.DeleteOptions{}))
	ignore(s.client.RbacV1().Roles(s.Namespace).Delete(ctx, s.ServiceAccount, metav1.DeleteOptions{}))
	ignore(s.client.CoreV1().ServiceAccounts(s.Namespace).Delete(ctx, s.ServiceAccount, metav1.DeleteOptions{}))
	return errors.Join(errs...)
}

// staleAfter is how old a remediation identity must be before a later run
// treats it as orphaned (a run killed mid-flight never revoked it). It is
// longer than any token TTL, so a live run is never swept.
const staleAfter = 15 * time.Minute

// SweepStale deletes KubeZilla remediation ServiceAccounts, Roles and
// RoleBindings in namespace that are older than staleAfter, and returns how
// many identities it removed.
func SweepStale(ctx context.Context, client kubernetes.Interface, namespace string) int {
	sel := metav1.ListOptions{LabelSelector: "app.kubernetes.io/managed-by=kubezilla,kubezilla.dev/purpose=remediation"}
	sas, err := client.CoreV1().ServiceAccounts(namespace).List(ctx, sel)
	if err != nil {
		return 0
	}
	n := 0
	for _, sa := range sas.Items {
		if time.Since(sa.CreationTimestamp.Time) < staleAfter {
			continue
		}
		s := &ScopedCredentials{ServiceAccount: sa.Name, Namespace: namespace, client: client}
		if s.Revoke(ctx) == nil {
			n++
		}
	}
	return n
}
