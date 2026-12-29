package remediation

import (
	"encoding/json"
	"fmt"
)

// Annotation keys KubeZilla stamps on every object it changes, so anyone
// reading the object with kubectl can see who approved the change, which
// model proposed it and which short-lived identity applied it.
const (
	AnnotationPlan       = "kubezilla.dev/plan"
	AnnotationStrategy   = "kubezilla.dev/strategy"
	AnnotationApprovedBy = "kubezilla.dev/approved-by"
	AnnotationModel      = "kubezilla.dev/model"
	AnnotationIdentity   = "kubezilla.dev/identity"
	AnnotationSPIFFE     = "kubezilla.dev/spiffe-id"
	AnnotationRolledBack = "kubezilla.dev/rolled-back"
)

// Attribute returns a copy of a strategic-merge patch with the given
// annotations merged into metadata.annotations. Empty values are skipped.
func Attribute(patch string, annotations map[string]string) (string, error) {
	if len(annotations) == 0 {
		return patch, nil
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(patch), &doc); err != nil {
		return "", fmt.Errorf("attribute patch: %w", err)
	}
	if doc == nil {
		doc = map[string]any{}
	}
	meta, _ := doc["metadata"].(map[string]any)
	if meta == nil {
		meta = map[string]any{}
	}
	ann, _ := meta["annotations"].(map[string]any)
	if ann == nil {
		ann = map[string]any{}
	}
	added := false
	for k, v := range annotations {
		if v != "" {
			ann[k] = v
			added = true
		}
	}
	if !added {
		return patch, nil
	}
	meta["annotations"] = ann
	doc["metadata"] = meta
	b, err := json.Marshal(doc)
	return string(b), err
}
