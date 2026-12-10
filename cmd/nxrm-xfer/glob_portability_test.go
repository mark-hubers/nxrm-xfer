package main

import (
	"path/filepath"
	"runtime"
	"testing"
)

// -Exclude AND find -Pattern MUST KEEP USING THE SAME MATCHER, AND THE DOCS
// MUST NAME THE RIGHT ONE.
//
// -AiHelp said "Go path.Match globs" while cmd_find.go and localfiles.go both
// call filepath.Match. On linux and darwin the two are identical - measured
// 2026-08-29, every case below agreed - so the mismatch was invisible here.
// They diverge on WINDOWS: filepath.Match treats a backslash as a path
// separator rather than an escape, because that is what it is there. A pattern
// escaping a glob character with a backslash therefore means one thing on the
// build box and another on the runner.
//
// This Mac cannot execute that difference; the Windows CI job can, and does,
// because this test runs on every platform. It pins the PORTABLE form the docs
// now recommend, so if the advice ever stops being true it fails where it
// matters rather than being reasoned about again.
func TestTheDocumentedPortableGlobFormWorksEverywhere(t *testing.T) {
	// A character class means the same thing on every platform. This is what
	// -AiHelp tells people to use instead of a backslash escape.
	for _, c := range []struct {
		pattern string
		name    string
		want    bool
	}{
		{"[*].rpm", "*.rpm", true}, // literal star, matched literally
		{"[*].rpm", "thing.rpm", false},
		{"*.rpm", "thing.rpm", true}, // the ordinary case still globs
		{"[abc].txt", "b.txt", true},
		{"?.txt", "a.txt", true},
	} {
		got, err := filepath.Match(c.pattern, c.name)
		if err != nil {
			t.Errorf("%s: pattern %q was rejected on %s: %v",
				c.name, c.pattern, runtime.GOOS, err)
			continue
		}
		if got != c.want {
			t.Errorf("filepath.Match(%q, %q) = %v on %s, want %v - the portable\n"+
				"form the docs recommend does not behave the same on this platform",
				c.pattern, c.name, got, runtime.GOOS, c.want)
		}
	}
}
