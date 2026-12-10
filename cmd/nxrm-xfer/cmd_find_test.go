package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
)

// The exit-code contract for find.
//
// This is the whole value of the command, so it is asserted rather than
// assumed. If "not found" and "something went wrong" ever collapse into one
// code, a script reads a dead VPN as "not published yet" and publishes again.
func TestNotFoundHasItsOwnExitCode(t *testing.T) {
	if exitNotFound == exitError {
		t.Fatal("not-found and general-error share a code - the distinction is gone")
	}
	if got := exitCodeFor(errNotFound); got != exitNotFound {
		t.Errorf("errNotFound gave exit %d, want %d", got, exitNotFound)
	}
	// Wrapped, because callers add context.
	wrapped := fmt.Errorf("looking for x: %w", errNotFound)
	if got := exitCodeFor(wrapped); got != exitNotFound {
		t.Errorf("wrapped errNotFound gave exit %d, want %d", got, exitNotFound)
	}
}

// Nothing that PREVENTED an answer may report 6.
func TestOnlyAGenuineAbsenceGetsNotFound(t *testing.T) {
	for name, err := range map[string]error{
		"auth":       fmt.Errorf("%w: rejected", errAuthFailed),
		"usage":      fmt.Errorf("%w: missing flag", errUsage),
		"verify":     fmt.Errorf("%w: 1 file", errVerifyFailed),
		"partial":    fmt.Errorf("%w: some failed", errPartial),
		"unexpected": errors.New("connection reset"),
	} {
		if got := exitCodeFor(err); got == exitNotFound {
			t.Errorf("%s error reported exit %d - a script would read it as "+
				"'not there' and publish again", name, got)
		}
	}
}

func TestUsageErrorsExitTwo(t *testing.T) {
	// The documented table says 2 for bad arguments. A documented code that is
	// not the one produced is worse than none.
	if got := exitCodeFor(fmt.Errorf("%w: -Path is required", errUsage)); got != exitUsage {
		t.Errorf("usage error gave exit %d, want %d", got, exitUsage)
	}
}

func TestExitCodeHelpListsEveryCode(t *testing.T) {
	// Captured rather than eyeballed: the help is what people script against,
	// so it must not drift from the constants.
	out := captureStdout(t, printExitCodes)
	for _, code := range []int{exitOK, exitError, exitUsage, exitAuth,
		exitVerify, exitPartial, exitNotFound} {
		if !strings.Contains(out, fmt.Sprintf("%d", code)) {
			t.Errorf("-ExitCodes does not mention code %d", code)
		}
	}
	// And it must explain the one that is not obvious.
	if !strings.Contains(out, "separate from 1") {
		t.Error("-ExitCodes does not explain why 6 is not 1")
	}
}

func TestBinaryFindReportsExistsAndMissing(t *testing.T) {
	bin := buildBinary(t)
	const body = "the artifact bytes"
	srv := fakeNexus(t, "raw", map[string]string{"/area/thing.jar": body}, nil)
	defer srv.Close()

	// present
	stdout, _, code := run(t, bin, nil, "find",
		"-RepoServerUrl", srv.URL, "-RepositoryName", "r",
		"-Path", "/area/thing.jar", "-Anonymous")
	if code != exitOK {
		t.Errorf("existing asset exited %d, want %d", code, exitOK)
	}
	if !strings.Contains(stdout, "found") {
		t.Errorf("did not report a find: %q", stdout)
	}

	// absent
	stdout, stderr, code := run(t, bin, nil, "find",
		"-RepoServerUrl", srv.URL, "-RepositoryName", "r",
		"-Path", "/area/missing.jar", "-Anonymous")
	if code != exitNotFound {
		t.Errorf("missing asset exited %d, want %d", code, exitNotFound)
	}
	// A find that found nothing is an answer, not a failure. An -ERROR- line
	// here is a red herring somebody spends an afternoon on.
	if strings.Contains(stderr, "-ERROR-") {
		t.Errorf("not-found printed an error line: %q", stderr)
	}
	if !strings.Contains(stdout, "not found") {
		t.Errorf("did not say it was absent: %q", stdout)
	}
}

func TestBinaryFindQuietPrintsNothing(t *testing.T) {
	bin := buildBinary(t)
	srv := fakeNexus(t, "raw", map[string]string{}, nil)
	defer srv.Close()

	// -Quiet exists so a script can rely on the exit code alone.
	stdout, _, code := run(t, bin, nil, "find",
		"-RepoServerUrl", srv.URL, "-RepositoryName", "r",
		"-Path", "/area/missing.jar", "-Anonymous", "-Quiet")
	if code != exitNotFound {
		t.Errorf("exited %d, want %d", code, exitNotFound)
	}
	if strings.TrimSpace(stdout) != "" {
		t.Errorf("-Quiet still printed: %q", stdout)
	}
}

// captureStdout runs fn and returns what it printed.
//
// printExitCodes writes to stdout because that is where a person expects help
// to go. Testing it means redirecting, and doing that through a pipe rather
// than restructuring the function keeps the production code plain.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	// Restored even if fn panics, or every later test writes into a closed pipe.
	defer func() { os.Stdout = old }()

	done := make(chan string, 1)
	go func() {
		var b strings.Builder
		_, _ = io.Copy(&b, r)
		done <- b.String()
	}()

	fn()
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return <-done
}
