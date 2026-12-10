package main

import (
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mark-hubers/nxrm-xfer/internal/ui"
)

// -Dryrun on a push that WOULD move something.
//
// The dry-run branch set a Reason and no flag, so PushResult.Outcome fell to
// its default and reported "internal: push reported no outcome" with a non-zero
// exit. The flag was broken for the only case it exists for.
//
// It survived because every dry-run test either pushed an empty directory or
// used files that were skipped, so the branch that decides "this one WOULD
// move" never ran - and the one test that did push files discarded both the
// exit code and stdout, checking only that the server received nothing. That
// stays true while the report is wrong.
func TestPushDryRunReportsWhatWouldMoveAndExitsZero(t *testing.T) {
	bin := buildBinary(t)
	var uploads atomic.Int64
	srv := fakeNexus(t, "raw", map[string]string{}, &uploads)
	defer srv.Close()

	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "thing.jar"),
		[]byte("the artifact bytes"), 0o644); err != nil {
		t.Fatal(err)
	}

	stdout, stderr, code := run(t, bin, nil, "push",
		"-RepoServerUrl", srv.URL, "-RepositoryName", "r", "-RepositoryPath", "area",
		"-LocalSource", src, "-Anonymous", "-Dryrun")

	if code != exitOK {
		t.Errorf("exit %d, want %d: %s", code, exitOK, stderr)
	}
	if strings.Contains(stderr, "reported no outcome") {
		t.Errorf("the dry run had no outcome state: %s", stderr)
	}
	if !strings.Contains(stdout, "Would upload: 1") {
		t.Errorf("the run does not say what would happen:\n%s", stdout)
	}
	// The point of the whole exercise: it must not claim anything moved.
	if strings.Contains(stdout, "Uploaded: 1") {
		t.Errorf("a dry run reported an upload:\n%s", stdout)
	}
	if !strings.Contains(stdout, "Nothing was changed") {
		t.Errorf("the summary does not say nothing changed:\n%s", stdout)
	}
	if n := uploads.Load(); n != 0 {
		t.Errorf("-Dryrun performed %d upload(s)", n)
	}
}

// The same flag on a pull, which failed the other way and was far worse.
//
// PullResult had no field for a successful download - success was "none of the
// above" - so the converter's DEFAULT was the success path. The dry-run branch
// returned early, matched none of the cases, and was reported as
// StateTransferred: every file listed as DOWNLOADED, their bytes counted as
// moved, exit 0, and nothing on disk.
//
// A quiet wrong answer from the flag people reach for precisely when they do
// not trust the run yet.
func TestPullDryRunDoesNotClaimItDownloadedAnything(t *testing.T) {
	bin := buildBinary(t)
	const body = "the artifact bytes"
	srv := fakeNexus(t, "raw", map[string]string{"/area/thing.jar": body}, nil)
	defer srv.Close()

	dir := t.TempDir()
	stdout, stderr, code := run(t, bin, nil, "pull",
		"-RepoServerUrl", srv.URL, "-RepositoryName", "r",
		"-RepositoryPathOrFile", "/area/thing.jar", "-LocalTarget", dir,
		"-Anonymous", "-Dryrun")

	if code != exitOK {
		t.Errorf("exit %d, want %d: %s", code, exitOK, stderr)
	}
	if strings.Contains(stdout, "Downloaded: 1") {
		t.Errorf("a dry run reported a download:\n%s", stdout)
	}
	if !strings.Contains(stdout, "Would download: 1") {
		t.Errorf("the run does not say what would happen:\n%s", stdout)
	}
	// And the disk agrees with the report, which is the check that would have
	// caught this from the outside.
	if _, err := os.Stat(filepath.Join(dir, "thing.jar")); err == nil {
		t.Error("-Dryrun wrote the file to disk")
	}
}

// A dry run must still answer the question when part of the tree is refused.
//
// In a dry run Count is always 0, so the all-refused rule - "every file was
// refused and nothing was transferred or skipped" - would fire on any preview
// containing a refusal and fail a healthy run. maven pushes refuse sidecars on
// every push, so this is the normal case, not an edge one.
func TestDryRunWithRefusalsIsNotAnAllRefusedFailure(t *testing.T) {
	sum := ui.Summary{Verb: "Uploaded", WouldVerb: "upload", Refused: 3, Would: 2}
	if err := verdict(sum, nil); err != nil {
		t.Errorf("a dry run with refusals was failed: %v", err)
	}
}

// And the rule it must NOT weaken: a real run that refused everything and moved
// nothing is still a failure.
func TestAllRefusedIsStillAFailureOutsideADryRun(t *testing.T) {
	sum := ui.Summary{Verb: "Uploaded", Refused: 3}
	if err := verdict(sum, nil); err == nil {
		t.Error("a run that refused every file reported success")
	}
}

// The summary line for a dry run, checked directly.
//
// The counters and the sentence are separate things: the run can classify every
// file correctly and still print a line that reads as though bytes moved, and
// this line is what gets pasted into a ticket on its own.
func TestDryRunSummaryLineDoesNotReadLikeATransfer(t *testing.T) {
	sum := ui.Summary{Verb: "Uploaded", WouldVerb: "upload",
		Would: 2, WouldBytes: 2048, Skipped: 1}
	got := sum.String()

	if !strings.Contains(got, "Would upload: 2") {
		t.Errorf("the count of what would move is missing: %q", got)
	}
	if !strings.Contains(got, "Nothing was changed") {
		t.Errorf("the line does not say nothing changed: %q", got)
	}
	// "Uploaded: 0" alongside "Would upload: 2" is noise that buries the
	// answer, and the zero is already implied by the sentence.
	if strings.Contains(got, "Uploaded: 0") {
		t.Errorf("the dry run line still reports a transfer count: %q", got)
	}
}
