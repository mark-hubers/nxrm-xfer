package nexus

import (
	"strings"
	"testing"
)

// FuzzNormaliseAssetPath holds the function to its three invariants for ANY
// input, not just the shapes the table test thought of. Path normalisation
// sits on every request this tool makes, and its history here is exactly the
// kind fuzzing exists for: the doubled-slash case was found in production
// (Nexus answers // with an error body the old PowerShell saved as if it
// were the artifact), and the backslash case is a Windows walk reaching a
// server that only speaks forward slashes.
//
// The invariants, each tied to a real failure mode:
//   - exactly one leading slash, and no doubled slash ANYWHERE: zero leading
//     means a request that matches nothing, and any // means the error body.
//   - no backslashes survive: a Windows path must not leak into a URL.
//   - idempotent: normalising twice must equal normalising once, or a value
//     that passes through two layers gets mangled by the second.
func FuzzNormaliseAssetPath(f *testing.F) {
	for _, seed := range []string{
		"team/area/file.jar", "/team/area/file.jar", "//team/area/file.jar",
		"team//area/file.jar", "team///area", // internal runs, not just leading
		`team\area\file.jar`, `C:\out\file.jar`, "", "/", "///", `\`,
		"a b/c+d", "examples/hello.txt",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, p string) {
		got := NormaliseAssetPath(p)
		if !strings.HasPrefix(got, "/") {
			t.Fatalf("no leading slash: %q -> %q", p, got)
		}
		if strings.Contains(got, "//") {
			t.Fatalf("a doubled slash survived: %q -> %q", p, got)
		}
		if strings.Contains(got, `\`) {
			t.Fatalf("a backslash survived: %q -> %q", p, got)
		}
		if again := NormaliseAssetPath(got); again != got {
			t.Fatalf("not idempotent: %q -> %q -> %q", p, got, again)
		}
	})
}
