package main

import (
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

// The short form must never guess. Each of these was accepted, and uploaded.
func TestPushShortFormRefusesWhatItCannotBeSureOf(t *testing.T) {
	here := t.TempDir()
	t.Chdir(here)
	for _, d := range []string{"testdir", "myrepo/team"} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, pos := range map[string][]string{
		"both words are on this machine, so the order cannot be told": {"testdir", "myrepo/team"},
		"swapped, and both exist":                                     {"myrepo/team", "testdir"},
		"a destination that starts with a dot is a local path":        {"testdir", "./otherrepo/team"},
	} {
		if _, _, _, err := pushShortForm(pos); !errors.Is(err, errUsage) {
			t.Errorf("%s: %q was accepted (err=%v)", name, pos, err)
		}
	}
	// The help says: no folder after the repository means the top of it.
	if _, repo, path, err := pushShortForm([]string{"testdir", "otherrepo"}); err != nil || repo != "otherrepo" || path != "" {
		t.Errorf("repository alone: repo=%q path=%q err=%v, want otherrepo and the top", repo, path, err)
	}
	// A space is part of a name. The long form keeps it, so this does too.
	if _, _, path, err := pushShortForm([]string{"testdir", "otherrepo/space "}); err != nil || path != "space " {
		t.Errorf("trailing space: path=%q err=%v, want %q", path, err, "space ")
	}
}

// After a bare --, nothing is a flag. Before this, a word after it could
// switch -Dryrun off.
func TestNothingAfterDoubleDashIsAFlag(t *testing.T) {
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var c commonFlags
	addCommon(fs, &c)
	pos, err := parseCommandWithPositionals(fs,
		[]string{"-RepoServerUrl", "http://x", "-Dryrun", "--", "a", "--dryrun=false"}, &c, 3)
	if err != nil || !c.dryRun || !slices.Equal(pos, []string{"a", "--dryrun=false"}) {
		t.Errorf("pos=%q dryRun=%v err=%v, want [a --dryrun=false], true, nil", pos, c.dryRun, err)
	}
}

// Through the binary, against a server that takes the upload, so the test
// sees where a file lands and whether one was sent at all.
func TestBinaryPushShortFormLandsWhereItSays(t *testing.T) {
	bin := buildBinary(t)
	var uploads atomic.Int64
	srv := fakeNexus(t, "raw", map[string]string{}, &uploads)
	defer srv.Close()
	here := t.TempDir()
	if err := os.MkdirAll(filepath.Join(here, "testdir", "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"testdir/one.txt", "testdir/sub/two.txt"} {
		if err := os.WriteFile(filepath.Join(here, f), []byte(f), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	src := filepath.Join(here, "testdir")
	base := []string{"-RepoServerUrl", srv.URL, "-Anonymous"}

	stdout, stderr, code := run(t, bin, nil, append([]string{"push", src, "r/team/test", "-Recurse"}, base...)...)
	out := stdout + stderr
	if code != exitOK || uploads.Load() != 2 ||
		!strings.Contains(out, "r/team/test/one.txt") || !strings.Contains(out, "r/team/test/sub/two.txt") {
		t.Errorf("short form: exit %d, %d upload(s)\n%s", code, uploads.Load(), out)
	}

	for name, args := range map[string][]string{
		"-RepositoryPath= says the top of the repository; the short form says a folder": {"push", src, "r/another/place", "-RepositoryPath="},
		"-RepositoryName= is typed, and is not the repository the short form names":     {"push", src, "r/another/place2", "-RepositoryName="},
		"-LocalSource= is typed, and is not what the short form sends":                  {"push", src, "r/another/place3", "-LocalSource="},
		"a flag after -- must not switch the dry run off":                               {"push", "-Dryrun", "--", src, "r/elsewhere", "--dryrun=false"},
	} {
		uploads.Store(0)
		_, _, code := run(t, bin, nil, append(args, base...)...)
		if uploads.Load() != 0 {
			t.Errorf("%s: %d file(s) uploaded, exit %d", name, uploads.Load(), code)
		}
	}
}

// A second word that cannot even be looked at is not known to be absent.
// Only "not there" lets the short form go ahead.
func TestPushShortFormRefusesADestinationItCannotCheck(t *testing.T) {
	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		t.Skip("needs a folder this user cannot look inside")
	}
	t.Chdir(t.TempDir())
	for _, d := range []string{"testdir", "locked/sub"} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod("locked", 0); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod("locked", 0o755) }()
	if _, _, _, err := pushShortForm([]string{"testdir", "locked/sub"}); !errors.Is(err, errUsage) {
		t.Errorf("accepted a destination that could not be checked (err=%v)", err)
	}
}

// A value is a value, even when it is --. scanArgs must skip it the way
// canonicalFlags does, or the flags after it stop being flags.
func TestScanArgsSkipsAValueThatLooksLikeTheEnd(t *testing.T) {
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	fs.String("RepositoryPath", "", "")
	fs.String("LocalSource", "", "")
	fs.Bool("Dryrun", false, "")
	typed, end := scanArgs(fs, []string{"-RepositoryPath", "--", "-LocalSource", "testdir", "--dryrun"})
	if end != -1 || !typed["repositorypath"] || !typed["localsource"] || !typed["dryrun"] {
		t.Errorf("end=%d typed=%v, want -1 and all three", end, typed)
	}
	if _, end := scanArgs(fs, []string{"-Dryrun", "--", "a"}); end != 1 {
		t.Errorf("a real -- at index 1 was reported at %d", end)
	}
}

// The both-are-local check must see the path the destination becomes, so a
// backslash spelling of a local folder is still caught.
func TestPushShortFormSeesALocalDestinationTypedWithBackslashes(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, d := range []string{"testdir", "myrepo/team"} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, _, err := pushShortForm([]string{"testdir", `myrepo\team`}); !errors.Is(err, errUsage) {
		t.Errorf("accepted a destination that is a local folder (err=%v)", err)
	}
}
