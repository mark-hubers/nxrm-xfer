package main

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// collect's one decision - descend or not - had no test at any level.
//
// Every binary push test wrote files at the top level only, so inverting the
// recurse condition would have kept the whole suite green while every real
// tree push uploaded the wrong file set. -Recurse defaults to false, which
// makes the non-recursive branch the one everybody hits first.
func TestCollectHonoursRecurse(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "top.jar"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(root, "deep")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "nested.jar"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	flat, err := collect(root, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(flat) != 1 || filepath.Base(flat[0]) != "top.jar" {
		t.Errorf("without recurse, collect = %v, want only top.jar", flat)
	}

	deep, err := collect(root, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(deep) != 2 {
		t.Errorf("with recurse, collect = %v, want both files", deep)
	}
}

// A committed symlink in a cloned tree, dist/notes.txt -> ~/.ssh/id_rsa,
// uploaded the key on a plain push of dist. A link that leads out of the
// folder being pushed stops the run before anything is read; a link that
// stays inside still works.
func TestCollectRefusesALinkThatLeavesTheFolder(t *testing.T) {
	outside := t.TempDir()
	secret := filepath.Join(outside, "id_fake")
	if err := os.WriteFile(secret, []byte("FAKE-SECRET"), 0o600); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "app.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("app.txt", filepath.Join(root, "same.txt")); err != nil {
		t.Skip("symlinks unavailable here:", err)
	}

	inside, err := collect(root, true)
	if err != nil || len(inside) != 2 {
		t.Fatalf("a link inside the folder: collect = %v, %v, want 2 files", inside, err)
	}

	for _, link := range []struct{ name, to string }{
		{"notes.txt", secret},
		{"cache", outside},
		{filepath.Join("deep", "notes.txt"), secret},
	} {
		t.Run(link.name, func(t *testing.T) {
			p := filepath.Join(root, link.name)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(link.to, p); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = os.Remove(p) }()
			files, err := collect(root, true)
			if !errors.Is(err, errUsage) {
				t.Fatalf("want a usage error (exit 2), got files %v, err %v", files, err)
			}
			if !strings.Contains(err.Error(), link.name) {
				t.Errorf("the error does not name the link %s: %v", link.name, err)
			}
		})
	}
}

// resolveConcurrency's three rules, none previously pinned: the floor of one,
// the cap, and debug forcing a single worker so the output stays readable.
func TestResolveConcurrencyRules(t *testing.T) {
	for _, c := range []struct {
		name      string
		want      int
		debugging bool
		expect    int
	}{
		{"zero becomes one", 0, false, 1},
		{"negative becomes one", -3, false, 1},
		{"ordinary value passes", 4, false, 4},
		{"above the cap is capped", 500, false, maxConcurrency},
		{"debug forces one", 8, true, 1},
		{"debug with one stays one", 1, true, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := resolveConcurrency(c.want, c.debugging, true); got != c.expect {
				t.Errorf("resolveConcurrency(%d, debug=%v) = %d, want %d",
					c.want, c.debugging, got, c.expect)
			}
		})
	}
}

// captureStderr runs fn with os.Stderr redirected and returns what it wrote.
//
// Not parallel-safe on purpose: it swaps a process-global. The tests using it
// are sequential, and the alternative - threading a writer through every
// warning in the tool - would be a larger change than the thing being pinned.
func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("making a pipe: %v", err)
	}
	saved := os.Stderr
	os.Stderr = w
	defer func() { os.Stderr = saved }()

	done := make(chan string, 1)
	go func() {
		var b strings.Builder
		_, _ = io.Copy(&b, r)
		done <- b.String()
	}()

	fn()
	_ = w.Close()
	return <-done
}

// THE CLAMP HAS TO SAY SO, AT BOTH ENDS.
//
// The rules above pin the returned NUMBER and nothing else, so a change that
// silently dropped the warning - while still clamping correctly - would pass
// the whole suite. That is the gap a review named on 2026-08-29, and it is the
// same shape as every other check that stops checking without failing.
//
// The low end mattered enough to fix: -Concurrency 0 is a plausible typo for 10
// and a plausible way to mean "no limit", and it used to be corrected in
// silence while the high end warned. A run that quietly ignored the flag just
// looked slow.
func TestTheConcurrencyClampSaysSoAtBothEnds(t *testing.T) {
	for _, c := range []struct {
		name  string
		want  int
		says  []string
		quiet bool
	}{
		{name: "below one warns", want: 0, says: []string{"-WARNING-", "below 1", "using 1"}},
		{name: "negative warns", want: -3, says: []string{"-WARNING-", "below 1"}},
		{name: "above the cap warns", want: 500, says: []string{"-WARNING-", "above the limit"}},
		{name: "an ordinary value says nothing", want: 4, says: nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			out := captureStderr(t, func() {
				resolveConcurrency(c.want, false, true)
			})
			if len(c.says) == 0 {
				if strings.TrimSpace(out) != "" {
					t.Errorf("a value inside the range warned anyway: %q", out)
				}
				return
			}
			for _, want := range c.says {
				if !strings.Contains(out, want) {
					t.Errorf("the warning does not mention %q:\n%s", want, out)
				}
			}
		})
	}
}

// The warnings go to STDERR, never stdout. stdout is the results stream that a
// caller redirects to a file expecting a table and a summary, and the repo has
// already had to move these once for that reason.
func TestTheClampWarningNeverTouchesStdout(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("making a pipe: %v", err)
	}
	saved := os.Stdout
	os.Stdout = w
	defer func() { os.Stdout = saved }()

	done := make(chan string, 1)
	go func() {
		var b strings.Builder
		_, _ = io.Copy(&b, r)
		done <- b.String()
	}()

	// Both clamp ends, plus the debug notice, with stderr left alone.
	resolveConcurrency(0, false, true)
	resolveConcurrency(500, false, true)
	resolveConcurrency(8, true, true)
	_ = w.Close()

	if out := <-done; out != "" {
		t.Errorf("a concurrency notice reached STDOUT, which is the results stream:\n%s", out)
	}
}

// A SYMLINK ALREADY IN -LocalTarget MUST NOT BE A WAY OUT OF IT.
//
// safeJoin's containment check was purely lexical: it joined root + the
// server's path and compared strings with filepath.Rel. That cannot see a
// symlink that was in the destination BEFORE the pull started.
//
// Measured 2026-08-29: with "escape" -> somewhere else inside the target, a
// server path of /area/escape/pwned.txt passed every check and resolved
// outside. It needs two things at once - a pre-existing symlink AND a server
// path through its name - which is narrower than plain ../ traversal, and is
// still the exact case the design claims to cover: the server chose the path,
// and the server is not trusted.
func TestASymlinkInTheTargetIsNotAWayOut(t *testing.T) {
	target := t.TempDir()
	outside := t.TempDir()

	if err := os.Symlink(outside, filepath.Join(target, "escape")); err != nil {
		t.Skipf("symlinks unavailable here: %v", err)
	}

	if _, err := safeJoin(target, "escape/pwned.txt"); err == nil {
		t.Error("a path through a symlink that leaves the target was ACCEPTED")
	}
	// Deeper, so the escape is not at the first level.
	if _, err := safeJoin(target, "escape/deeper/pwned.txt"); err == nil {
		t.Error("a deeper path through the escaping symlink was ACCEPTED")
	}
}

// The positive controls. A guard that refuses everything is not a guard, and
// downloads land in directories that DO NOT EXIST YET - resolving the full
// path directly would fail on every legitimate pull.
func TestOrdinaryAndNotYetExistingPathsStillWork(t *testing.T) {
	target := t.TempDir()

	for _, rel := range []string{
		"thing.jar",
		"area/thing.jar",   // parent does not exist yet
		"a/b/c/d/deep.txt", // several levels do not exist yet
	} {
		if _, err := safeJoin(target, rel); err != nil {
			t.Errorf("a legitimate path was refused (%q): %v", rel, err)
		}
	}

	// A symlink that stays INSIDE the target is fine. Refusing it would break
	// a target the user deliberately arranged.
	inner := filepath.Join(target, "real")
	if err := os.MkdirAll(inner, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(inner, filepath.Join(target, "link")); err != nil {
		t.Skipf("symlinks unavailable here: %v", err)
	}
	if _, err := safeJoin(target, "link/thing.jar"); err != nil {
		t.Errorf("a symlink staying inside the target was refused: %v", err)
	}
}
