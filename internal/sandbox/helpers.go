package sandbox

import (
	"crypto/sha256"
	"encoding/hex"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func listOneOpts() metav1.ListOptions { return metav1.ListOptions{Limit: 1} }

func createOpts() metav1.CreateOptions { return metav1.CreateOptions{} }

// shortHash returns a stable 8-char hex id for naming sandboxes deterministically.
func shortHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])[:8]
}
