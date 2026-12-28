package remediation

import (
	"encoding/json"
	"testing"
)

func TestAttribute(t *testing.T) {
	got, err := Attribute(`{"spec":{"replicas":2},"metadata":{"annotations":{"keep":"me"}}}`,
		map[string]string{AnnotationPlan: "p1", AnnotationModel: "", AnnotationIdentity: "system:serviceaccount:a:b"})
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Spec     map[string]any `json:"spec"`
		Metadata struct {
			Annotations map[string]string `json:"annotations"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal([]byte(got), &doc); err != nil {
		t.Fatal(err)
	}
	a := doc.Metadata.Annotations
	if a["keep"] != "me" || a[AnnotationPlan] != "p1" || a[AnnotationIdentity] == "" {
		t.Errorf("annotations: %v", a)
	}
	if _, ok := a[AnnotationModel]; ok {
		t.Error("empty values must be skipped")
	}
	if doc.Spec["replicas"] != float64(2) {
		t.Errorf("spec lost: %v", doc.Spec)
	}
	if same, _ := Attribute(`{"spec":{}}`, nil); same != `{"spec":{}}` {
		t.Errorf("nil annotations changed the patch: %s", same)
	}
	if _, err := Attribute(`[{"op":"add"}]`, map[string]string{"a": "b"}); err == nil {
		t.Error("a JSON patch array should be refused")
	}
}
