package main

import (
	"runtime/debug"
	"testing"
)

// `go install ...@v1.3.0` does not run build-nxrm-xfer, so nothing stamps the
// version and the tool said "dev (unknown)". Go records the module version in
// the binary for exactly that kind of build. This pins when it is used.
func TestVersionFallsBackToTheModuleVersion(t *testing.T) {
	module := func(v string, settings ...debug.BuildSetting) *debug.BuildInfo {
		return &debug.BuildInfo{Main: debug.Module{Version: v}, Settings: settings}
	}
	fromGit := debug.BuildSetting{Key: "vcs.revision", Value: "64fde28"}

	cases := []struct {
		name        string
		version     string
		built       string
		info        *debug.BuildInfo
		ok          bool
		wantVersion string
		wantBuilt   string
	}{
		{"go install of a tag", "dev", "unknown", module("v1.3.1"), true, "v1.3.1", "go install"},
		{"go install of a commit", "dev", "unknown", module("v1.3.1-0.20261210215004-64fde28aaaaa"), true,
			"v1.3.1-0.20261210215004-64fde28aaaaa", "go install"},
		{"the build script's stamp wins", "v1.3.0", "2026-12-10", module("v9.9.9"), true, "v1.3.0", "2026-12-10"},
		{"a plain go build in a checkout stays dev", "dev", "unknown", module("v1.3.1-0.2026+dirty", fromGit), true, "dev", "unknown"},
		{"go build with no module version", "dev", "unknown", module("(devel)"), true, "dev", "unknown"},
		{"an empty module version", "dev", "unknown", module(""), true, "dev", "unknown"},
		{"no build info at all", "dev", "unknown", nil, false, "dev", "unknown"},
	}
	for _, c := range cases {
		gotVersion, gotBuilt := stampFromBuildInfo(c.version, c.built, c.info, c.ok)
		if gotVersion != c.wantVersion || gotBuilt != c.wantBuilt {
			t.Errorf("%s: got %q (%q), want %q (%q)", c.name, gotVersion, gotBuilt, c.wantVersion, c.wantBuilt)
		}
	}
}
