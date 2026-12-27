// Package version holds build metadata, injected at link time via -ldflags.
package version

import "runtime/debug"

// Version is the KubeZilla version, set by the build (Makefile / goreleaser).
// Builds without -ldflags, such as `go install ...@v0.2.0`, fall back to the
// module version Go records in the binary.
var Version = "dev"

func init() {
	if Version != "dev" {
		return
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		if v := moduleVersion(info); v != "" {
			Version = v
		}
	}
}

// moduleVersion returns the main module's version, or "" for local builds,
// which Go reports as "(devel)".
func moduleVersion(info *debug.BuildInfo) string {
	if v := info.Main.Version; v != "" && v != "(devel)" {
		return v
	}
	return ""
}

// Banner is the little roar we print on startup.
const Banner = `
  _  __     _           _____ _ _ _
 | |/ /   _| |__   ___ |__  /(_) | | __ _
 | ' / | | | '_ \ / _ \  / / | | | |/ _' |
 | . \ |_| | |_) |  __/ / /_ | | | | (_| |
 |_|\_\__,_|_.__/ \___|/____||_|_|_|\__,_|  🦖
   the autonomous (and caged) Kubernetes SRE
`
