package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Leftover positional arguments are refused.
//
// Go's flag package STOPS at the first non-flag argument and leaves the rest in
// fs.Args(), which every command used to discard. One stray word silently
// dropped every flag after it:
//
//	find -RepositoryName repo -Path team/area typo -Recurse
//
// -Recurse was dropped, an exact lookup ran against a folder, and the tool
// returned exit 6 - "it is not there" - for a folder that IS there. The calling
// script then publishes.
func TestStrayArgumentIsRefusedNotIgnored(t *testing.T) {
	bin := buildBinary(t)
	srv := fakeNexus(t, "raw", map[string]string{"/area/thing.jar": "x"}, nil)
	defer srv.Close()

	// Since positionals landed (2026-09-02) find PARSES flags after a
	// positional instead of dropping them - the original hazard this test
	// guarded is now structurally gone for find and pull. What remains true:
	// a junk positional must still be a loud exit 2, never a false
	// not-found.
	_, stderr, code := run(t, bin, nil, "find",
		"-RepoServerUrl", srv.URL, "-RepositoryName", "r",
		"-Path", "/area", "typo", "-Recurse", "-Anonymous")

	// The critical assertion: NOT 6. A false "not found" is the dangerous
	// outcome, because the script acts on it.
	if code == exitNotFound {
		t.Fatal("a junk positional produced a false not-found - a script would publish")
	}
	if code != exitUsage {
		t.Errorf("exit %d, want %d", code, exitUsage)
	}
	if !strings.Contains(stderr, "typo") {
		t.Errorf("error does not name the stray argument: %q", stderr)
	}

	// push takes positionals too now (push LOCAL REPO/PATH), so it reads
	// flags after one, the same as find and pull. A stray word is still a
	// loud exit 2 that names it.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, stderr, code = run(t, bin, nil, "push",
		"-RepoServerUrl", srv.URL, "-RepositoryName", "r",
		"-RepositoryPath", "area", "-LocalSource", dir, "typo", "-Anonymous")
	if code != exitUsage {
		t.Errorf("push with a stray argument exited %d, want %d", code, exitUsage)
	}
	if !strings.Contains(stderr, "typo") {
		t.Errorf("push's error does not name the stray argument: %q", stderr)
	}
}

func TestMalformedExcludeIsRefused(t *testing.T) {
	// A pattern that cannot compile matched nothing and reported nothing, so
	// the file it was meant to hold back was uploaded. The exclusion list is
	// how a key or a .env is kept out of an artifact push.
	bin := buildBinary(t)
	srv := fakeNexus(t, "raw", map[string]string{}, nil)
	defer srv.Close()

	dir := t.TempDir()
	_, stderr, code := run(t, bin, nil, "push",
		"-RepoServerUrl", srv.URL, "-RepositoryName", "r", "-RepositoryPath", "x",
		"-LocalSource", dir, "-Anonymous", "-Exclude", "[abc")

	if code != exitUsage {
		t.Errorf("exit %d, want %d", code, exitUsage)
	}
	if !strings.Contains(stderr, "[abc") {
		t.Errorf("error does not name the bad pattern: %q", stderr)
	}
}

func TestValidExcludeStillWorks(t *testing.T) {
	// The positive control. A guard that rejects everything is not a guard.
	//
	// It pushes REAL FILES, some excluded and some not. It used to push an
	// empty directory, so no pattern was ever applied to anything and it
	// passed whether the exclusion code worked, rejected everything, or was
	// never called - the third empty-directory control found in this suite.
	bin := buildBinary(t)
	srv := fakeNexus(t, "raw", map[string]string{}, nil)
	defer srv.Close()

	src := t.TempDir()
	for _, n := range []string{"keep.jar", "noisy.log", "secret.txt"} {
		if err := os.WriteFile(filepath.Join(src, n), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	stdout, stderr, code := run(t, bin, nil, "push",
		"-RepoServerUrl", srv.URL, "-RepositoryName", "r", "-RepositoryPath", "x",
		"-LocalSource", src, "-Anonymous", "-Dryrun",
		"-Exclude", "*.log", "-Exclude", "secret.*")
	if code != exitOK {
		t.Errorf("valid patterns were rejected: exit %d: %s", code, stderr)
	}
	// The patterns did something: one file survives, two do not.
	if !strings.Contains(stdout, "keep.jar") {
		t.Errorf("the file that should survive is missing:\n%s", stdout)
	}
	if strings.Contains(stdout, "noisy.log") || strings.Contains(stdout, "secret.txt") {
		t.Errorf("an excluded file was still pushed:\n%s", stdout)
	}
}

// Pointing -LocalSource somewhere empty must not read as a successful publish.
func TestPushRefusesAnEmptySource(t *testing.T) {
	bin := buildBinary(t)
	srv := fakeNexus(t, "raw", map[string]string{}, nil)
	defer srv.Close()

	_, stderr, code := run(t, bin, nil, "push",
		"-RepoServerUrl", srv.URL, "-RepositoryName", "r", "-RepositoryPath", "x",
		"-LocalSource", t.TempDir(), "-Anonymous", "-Dryrun")
	if code != exitUsage {
		t.Errorf("an empty source exited %d, want %d", code, exitUsage)
	}
	if !strings.Contains(stderr, "nothing to push") {
		t.Errorf("the error does not say what happened: %q", stderr)
	}
}

// And excluding everything is the same outcome by a different route.
func TestPushRefusesWhenEverythingIsExcluded(t *testing.T) {
	bin := buildBinary(t)
	srv := fakeNexus(t, "raw", map[string]string{}, nil)
	defer srv.Close()

	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "only.log"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, stderr, code := run(t, bin, nil, "push",
		"-RepoServerUrl", srv.URL, "-RepositoryName", "r", "-RepositoryPath", "x",
		"-LocalSource", src, "-Anonymous", "-Dryrun", "-Exclude", "*.log")
	if code != exitUsage {
		t.Errorf("an all-excluded source exited %d, want %d", code, exitUsage)
	}
	if !strings.Contains(stderr, "were excluded") {
		t.Errorf("the error does not name the cause: %q", stderr)
	}
}
