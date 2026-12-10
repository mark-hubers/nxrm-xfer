package xfer

import (
	"strings"
	"testing"
)

// FuzzAssetPathFor throws arbitrary repo paths, roots and file paths at the
// function that decides where a local file lands in the repository. Its
// contract, for any input it ACCEPTS (err == nil) - with no carve-outs for
// any source of input:
//
//   - dir never starts or ends with a slash, and never contains a doubled
//     one - the doubled-slash case is the Nexus error-body trap, and the
//     single-pass ReplaceAll this test found is why the collapse is a loop.
//   - dir never contains a ".." segment from ANY source. From the walk it
//     is an escape; in the user's repoPath it is a URL the server would
//     reinterpret. Both are refused, which is a stronger invariant than
//     policing sources one by one.
//   - name is exactly one real element: never empty, never ".", "..", or a
//     bare root, and never containing a separator of EITHER kind - on unix
//     a backslash is a legal filename character, but the server treats it
//     as a separator, so accepting one would silently rename the file into
//     a nested path. Backslashes never appear in dir either: from the walk
//     they are refused, and in repoPath they are the user spelling a
//     separator the Windows way and are converted.
func FuzzAssetPathFor(f *testing.F) {
	f.Add("team/area", "/src", "/src/sub/file.jar")
	f.Add("/team//area/", "/src", "/src/file.jar")
	f.Add("a///b", "/src", "/src/x/y.txt")
	f.Add("team", "/src", "/other/escape.txt")
	f.Add("", "", "file.txt")
	f.Add("r", ".", "sub/f.bin")
	f.Add("r", "/a/b", "/a/b/../outside.txt")
	// On unix `..\evil` is ONE directory name, so filepath.Rel returns it as
	// one segment and a prefix-only "../" guard waves it through - then the
	// later backslash normalisation turns it into a real "../" in the URL.
	// This seed is what holds the guard to per-segment checking.
	f.Add("r", "/a", `/a/..\evil/f.txt`)
	// A file NAMED with a backslash - legal on unix, a separator on the
	// server. The reviewer's probe that beat the first version of this test.
	f.Add("repo", "/a", `/a/sub\evil.txt`)
	f.Add(`win\style\repo`, "/a", "/a/f.txt") // repoPath backslash = separator
	// The outside-review probes of 2026-09-02: a ".." typed into repoPath reached
	// the server URL verbatim, and a localFile ending in ".." produced ".."
	// as the NAME. Both refused now; these seeds hold it.
	f.Add("team/../../etc", "/a", "/a/file.jar")
	f.Add("r", "/a", "/a/b/..")
	f.Fuzz(func(t *testing.T, repoPath, localRoot, localFile string) {
		dir, name, err := AssetPathFor(repoPath, localRoot, localFile)
		if err != nil {
			return // a refusal is a fine answer; the invariants bind acceptances
		}
		if strings.HasPrefix(dir, "/") || strings.HasSuffix(dir, "/") {
			t.Fatalf("dir has an edge slash: %q %q %q -> dir %q", repoPath, localRoot, localFile, dir)
		}
		if strings.Contains(dir, "//") {
			t.Fatalf("dir has a doubled slash: %q %q %q -> dir %q", repoPath, localRoot, localFile, dir)
		}
		if strings.Contains(dir, `\`) {
			t.Fatalf("a backslash survived into dir: %q %q %q -> dir %q", repoPath, localRoot, localFile, dir)
		}
		for _, seg := range strings.Split(dir, "/") {
			if seg == ".." {
				t.Fatalf("a .. segment reached dir: %q %q %q -> dir %q", repoPath, localRoot, localFile, dir)
			}
		}
		if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
			t.Fatalf("bad name: %q %q %q -> name %q", repoPath, localRoot, localFile, name)
		}
	})
}
