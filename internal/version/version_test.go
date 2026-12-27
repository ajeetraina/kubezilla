package version

import (
	"runtime/debug"
	"testing"
)

func TestModuleVersion(t *testing.T) {
	for in, want := range map[string]string{
		"v0.2.0":                               "v0.2.0",
		"(devel)":                              "",
		"":                                     "",
		"v0.3.0-0.20261227180421-cf11faa1b2c3": "v0.3.0-0.20261227180421-cf11faa1b2c3",
	} {
		info := &debug.BuildInfo{Main: debug.Module{Version: in}}
		if got := moduleVersion(info); got != want {
			t.Errorf("moduleVersion(%q) = %q, want %q", in, got, want)
		}
	}
}
