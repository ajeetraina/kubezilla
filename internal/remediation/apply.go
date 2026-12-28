package remediation

import (
	"context"
	"fmt"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
)

// FieldManager identifies KubeZilla's writes in managedFields.
const FieldManager = "kubezilla"

// Apply executes one typed action with the given client. The client is meant
// to carry only the action's scoped credentials, so the API server — not
// KubeZilla — enforces that the action cannot touch anything else.
//
// Freshly-created RBAC can take a moment to propagate, so a Forbidden answer is
// retried briefly before giving up.
func Apply(ctx context.Context, dyn dynamic.Interface, a Action) error {
	gvr := schema.GroupVersionResource{Group: a.Target.Group, Version: a.Target.Version, Resource: a.Target.Resource}
	var err error
	for attempt := 0; attempt < 10; attempt++ {
		switch a.Type {
		case ActionPatch:
			_, err = dyn.Resource(gvr).Namespace(a.Target.Namespace).Patch(ctx, a.Target.Name,
				types.StrategicMergePatchType, []byte(a.Patch), metav1.PatchOptions{FieldManager: FieldManager})
		default:
			return fmt.Errorf("action %s is not executable yet", a.Type)
		}
		if err == nil || !apierrors.IsForbidden(err) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	return err
}
