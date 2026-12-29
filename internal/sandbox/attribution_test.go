package sandbox

import (
	"strings"
	"testing"

	"github.com/ajeetraina/kubezilla/internal/remediation"
)

func TestAttributedStampsActionsAndRollbacks(t *testing.T) {
	rb := remediation.Action{Type: remediation.ActionPatch, Patch: `{"spec":{"x":1}}`}
	in := []remediation.Action{{Type: remediation.ActionPatch, Patch: `{"spec":{"x":2}}`, Rollback: &rb}}
	out, err := attributed(in, map[string]string{remediation.AnnotationPlan: "abc"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out[0].Patch, `"kubezilla.dev/plan":"abc"`) {
		t.Errorf("action not stamped: %s", out[0].Patch)
	}
	if !strings.Contains(out[0].Rollback.Patch, `"kubezilla.dev/rolled-back":"true"`) {
		t.Errorf("rollback not marked: %s", out[0].Rollback.Patch)
	}
	if in[0].Patch != `{"spec":{"x":2}}` || rb.Patch != `{"spec":{"x":1}}` {
		t.Error("attributed mutated the original plan")
	}
}

func TestSPIFFEIDAndLabelValue(t *testing.T) {
	if got := SPIFFEID("", "shop", "kz-exec-1"); got != "spiffe://cluster.local/ns/shop/sa/kz-exec-1" {
		t.Errorf("SPIFFEID: %s", got)
	}
	if got := labelValue("-plan/ID:42 ok-"); got != "planID42ok" {
		t.Errorf("labelValue: %q", got)
	}
}
