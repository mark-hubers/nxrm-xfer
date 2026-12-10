package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// The destination for a recursive pull comes from the Nexus listing, which is
// data from the server. filepath.Join CLEANS ".." rather than rejecting it, so
// an asset path containing ../ walked out of -LocalTarget and wrote wherever it
// liked.
func TestSafeJoinRefusesAnythingThatEscapes(t *testing.T) {
	root := t.TempDir()
	for _, rel := range []string{
		"../outside.jar",
		"a/../../outside.jar",
		"a/b/../../../outside.jar",
		"./../../outside.jar",
	} {
		if got, err := safeJoin(root, rel); err == nil {
			t.Errorf("safeJoin(%q) allowed %q - it escapes the target", rel, got)
		}
	}
}

func TestSafeJoinRefusesAbsolutePaths(t *testing.T) {
	root := t.TempDir()
	// Refused before cleaning, so it is rejected rather than reinterpreted.
	//
	// Every platform's absolute forms, refused on every platform. The first
	// Windows CI run proved why: filepath.IsAbs("/etc/passwd") is false there,
	// the guard never fired, and the same input got a different answer than it
	// gets on Linux. Server data does not change meaning with the runner's OS.
	for _, rel := range []string{
		"/etc/passwd",
		"/tmp/elsewhere.jar",
		`\etc\passwd`,
		`C:\evil.jar`,
		`c:\evil.jar`,
		`C:evil.jar`, // drive-relative: no slash, still names a drive
		`\\server\share\evil.jar`,
	} {
		if _, err := safeJoin(root, rel); err == nil {
			t.Errorf("safeJoin allowed the absolute path %q", rel)
		}
	}
}

// The positive control. A guard that refuses everything is not a guard.
func TestSafeJoinAllowsOrdinaryPaths(t *testing.T) {
	root := t.TempDir()
	for _, rel := range []string{
		"thing.jar",
		"a/b/c/thing.jar",
		"el7/noarch/package-1.2.3.rpm",
		// A .. that stays inside is fine - it resolves to a real place.
		"a/b/../c/thing.jar",
	} {
		got, err := safeJoin(root, rel)
		if err != nil {
			t.Errorf("safeJoin(%q) was refused: %v", rel, err)
			continue
		}
		if !strings.HasPrefix(got, root) {
			t.Errorf("safeJoin(%q) = %q, outside %q", rel, got, root)
		}
	}
}

func TestSafeJoinRefusesEmpty(t *testing.T) {
	if _, err := safeJoin(t.TempDir(), ""); err == nil {
		t.Error("an empty path was accepted")
	}
}

// The error must name the offending path, or nobody can tell which asset did it.
func TestSafeJoinErrorNamesThePath(t *testing.T) {
	_, err := safeJoin(t.TempDir(), "../escape.jar")
	if err == nil {
		t.Fatal("no error")
	}
	if !strings.Contains(err.Error(), "escape.jar") {
		t.Errorf("error does not name the path: %v", err)
	}
}

// A nested path that resolves inside must produce a real nested destination,
// not a flattened one.
func TestSafeJoinKeepsTheDirectoryStructure(t *testing.T) {
	root := t.TempDir()
	got, err := safeJoin(root, "el9/x86_64/thing.rpm")
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(root, "el9", "x86_64", "thing.rpm")
	if got != want {
		t.Errorf("safeJoin = %q, want %q", got, want)
	}
}
