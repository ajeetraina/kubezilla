// Package version holds build metadata, injected at link time via -ldflags.
package version

// Version is the KubeZilla version, set by the build (Makefile / goreleaser).
var Version = "v0.1.0-dev"

// Banner is the little roar we print on startup.
const Banner = `
  _  __     _           _____ _ _ _
 | |/ /   _| |__   ___ |__  /(_) | | __ _
 | ' / | | | '_ \ / _ \  / / | | | |/ _' |
 | . \ |_| | |_) |  __/ / /_ | | | | (_| |
 |_|\_\__,_|_.__/ \___|/____||_|_|_|\__,_|  🦖
   the autonomous (and caged) Kubernetes SRE
`
