package main

import "runtime/debug"

// installedBy is what the build date reads when the version came from the
// module, not from build-nxrm-xfer. The module version carries no date.
const installedBy = "go install"

// A build made with `go install ...@v1.3.1` never runs build-nxrm-xfer, so
// nothing stamps the version. Go records the module version in the binary for
// that build, and this picks it up before anything reads the version.
func init() {
	info, ok := debug.ReadBuildInfo()
	version, built = stampFromBuildInfo(version, built, info, ok)
}

// stampFromBuildInfo returns the version and build date to report.
//
// A stamp from build-nxrm-xfer always wins. The module version is used only
// when the binary was built from a downloaded module. A plain `go build` in a
// checkout stays "dev": Go gives it a made-up version from the working tree,
// and "dev" is what the update check and the tests key on.
func stampFromBuildInfo(version, built string, info *debug.BuildInfo, ok bool) (string, string) {
	if version != "dev" || !ok || info == nil {
		return version, built
	}
	moduleVersion := info.Main.Version
	if moduleVersion == "" || moduleVersion == "(devel)" {
		return version, built
	}
	for _, setting := range info.Settings {
		if setting.Key == "vcs.revision" {
			return version, built
		}
	}
	return moduleVersion, installedBy
}
