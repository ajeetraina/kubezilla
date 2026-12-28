package analyzer

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"strings"
	"time"
)

// ErrCosignNotFound is returned by NewCosignVerifier when cosign is not on
// PATH; callers should skip signature checks rather than fail.
var ErrCosignNotFound = errors.New("cosign not found on PATH")

// CosignVerifier verifies image signatures by shelling out to `cosign verify`,
// which keeps sigstore's large dependency tree out of the kz binary.
type CosignVerifier struct {
	// Key is a public key path or KMS URI. When empty, keyless signatures are
	// verified against Identity and Issuer.
	Key string
	// Identity and Issuer are regular expressions for the keyless signing
	// certificate's identity and OIDC issuer. Empty means "any".
	Identity, Issuer string
	// Timeout bounds one verification (registry + transparency log calls).
	Timeout time.Duration

	bin string
	run func(ctx context.Context, bin string, args ...string) (stderr string, err error)
}

// NewCosignVerifier finds cosign on PATH.
func NewCosignVerifier() (*CosignVerifier, error) {
	bin, err := exec.LookPath("cosign")
	if err != nil {
		return nil, ErrCosignNotFound
	}
	return &CosignVerifier{bin: bin, Timeout: 45 * time.Second}, nil
}

// Args returns the cosign command line used to verify image.
func (v *CosignVerifier) Args(image string) []string {
	args := []string{"verify", "--output", "json"}
	if v.Key != "" {
		args = append(args, "--key", v.Key)
	} else {
		args = append(args,
			"--certificate-identity-regexp", orAny(v.Identity),
			"--certificate-oidc-issuer-regexp", orAny(v.Issuer))
	}
	return append(args, "--", image)
}

// Verify implements SignatureVerifier.
func (v *CosignVerifier) Verify(ctx context.Context, image string) (bool, string) {
	if v.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, v.Timeout)
		defer cancel()
	}
	run := v.run
	if run == nil {
		run = runCosign
	}
	stderr, err := run(ctx, v.bin, v.Args(image)...)
	if err == nil {
		return true, ""
	}
	if ctx.Err() != nil {
		return false, "cosign timed out"
	}
	return false, lastLine(stderr)
}

func runCosign(ctx context.Context, bin string, args ...string) (string, error) {
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stderr.String(), err
}

func orAny(re string) string {
	if re == "" {
		return ".*"
	}
	return re
}

// lastLine keeps cosign's final error line, trimmed to fit a finding.
func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	l := strings.TrimSpace(lines[len(lines)-1])
	l = strings.TrimPrefix(l, "Error: ")
	l = strings.TrimPrefix(l, "error during command execution: ")
	if len(l) > 160 {
		l = l[:157] + "..."
	}
	return l
}
