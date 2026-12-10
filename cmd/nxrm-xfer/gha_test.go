package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExitCodesAreDistinct(t *testing.T) {
	for _, c := range []struct {
		err  error
		want int
		what string
	}{
		{nil, exitOK, "no error"},
		{errors.New("boom"), exitError, "unexpected"},
		{fmt.Errorf("%w: bad", errAuthFailed), exitAuth, "auth"},
		{fmt.Errorf("%w: 2 files", errVerifyFailed), exitVerify, "verify"},
		{fmt.Errorf("%w: x", errPartial), exitPartial, "partial"},
	} {
		if got := exitCodeFor(c.err); got != c.want {
			t.Errorf("%s: exit %d, want %d", c.what, got, c.want)
		}
	}
}

func TestExitCodeSurvivesWrapping(t *testing.T) {
	// Codes are matched with errors.Is, not by string, so a message can be
	// improved without breaking a pipeline that branches on the code.
	deep := fmt.Errorf("while pulling: %w", fmt.Errorf("%w: rejected", errAuthFailed))
	if got := exitCodeFor(deep); got != exitAuth {
		t.Errorf("wrapped auth error gave exit %d, want %d", got, exitAuth)
	}
}

func TestActionsHelpersAreInertOutsideActions(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	if inActions() {
		t.Fatal("inActions true with the variable empty")
	}
	// The whole design constraint: CI niceties must not appear for someone
	// running this by hand. A summary file must not even be touched.
	dir := t.TempDir()
	path := filepath.Join(dir, "summary.md")
	t.Setenv("GITHUB_STEP_SUMMARY", path)
	ghaSummary("title", "body")
	if _, err := os.Stat(path); err == nil {
		t.Error("wrote a job summary outside GitHub Actions")
	}
}

func TestActionsSummaryIsWritten(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "true")
	dir := t.TempDir()
	path := filepath.Join(dir, "summary.md")
	t.Setenv("GITHUB_STEP_SUMMARY", path)

	ghaSummary("Nexus push", "Uploaded: 2\nSkipped: 0")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("no summary written: %v", err)
	}
	got := string(b)
	for _, want := range []string{"### Nexus push", "Uploaded: 2", "```"} {
		if !strings.Contains(got, want) {
			t.Errorf("summary missing %q:\n%s", want, got)
		}
	}
}

func TestActionsSummaryAppends(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "true")
	path := filepath.Join(t.TempDir(), "summary.md")
	t.Setenv("GITHUB_STEP_SUMMARY", path)

	// Two steps in one job both write here. Truncating would silently discard
	// the first step's report.
	ghaSummary("first", "one")
	ghaSummary("second", "two")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "one") || !strings.Contains(string(b), "two") {
		t.Errorf("second write replaced the first:\n%s", b)
	}
}

// A SUMMARY THAT CANNOT BE WRITTEN MUST BE SILENT, NOT MERELY NON-FATAL.
//
// The original version of this test called ghaSummary and asserted NOTHING -
// it proved the call does not panic and no more. A review flagged it as the
// only assertion-free test in the repo, correctly.
//
// The property worth pinning is stronger than "does not crash": a step summary
// is a courtesy, so failing to write one must not fail the transfer AND must
// not print anything. A warning here would appear in every job on a runner
// that sets no summary path, training people to ignore this tool's output -
// and stdout is the results stream a caller redirects to a file.
func TestActionsSummaryMissingPathIsSilentAndNotFatal(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "true")
	t.Setenv("GITHUB_STEP_SUMMARY", "")

	rOut, wOut, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	rErr, wErr, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldOut, oldErr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = wOut, wErr
	defer func() { os.Stdout, os.Stderr = oldOut, oldErr }()

	outCh := make(chan string, 1)
	errCh := make(chan string, 1)
	go func() {
		var b strings.Builder
		_, _ = io.Copy(&b, rOut)
		outCh <- b.String()
	}()
	go func() {
		var b strings.Builder
		_, _ = io.Copy(&b, rErr)
		errCh <- b.String()
	}()

	ghaSummary("title", "body")

	_ = wOut.Close()
	_ = wErr.Close()

	if got := <-outCh; got != "" {
		t.Errorf("a missing summary path wrote to STDOUT, which is the results stream: %q", got)
	}
	if got := <-errCh; got != "" {
		t.Errorf("a missing summary path warned on stderr; it must be silent: %q", got)
	}
}

func TestActionsErrorAnnotationEncodesNewlines(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "true")
	// Actions keeps only the first line of an annotation unless newlines are
	// encoded - and the useful part of these messages is the second and third.
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = w
	ghaError(errors.New("line one\nline two"))
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	os.Stderr = old

	buf := make([]byte, 4096)
	n, _ := r.Read(buf)
	got := string(buf[:n])
	if !strings.Contains(got, "::error title=nxrm-xfer::") {
		t.Errorf("no annotation emitted: %q", got)
	}
	if !strings.Contains(got, "%0A") {
		t.Errorf("newline not encoded, Actions would drop line two: %q", got)
	}
	if strings.Contains(got, "line one\nline two") {
		t.Errorf("raw newline survived: %q", got)
	}
}

// THE ORDER OF THE THREE REPLACEMENTS IS THE CONTRACT.
//
// The runner decodes %25, %0D and %0A in an ::error:: message. Its own encoder
// (actions/toolkit, command.ts) does % first, then CR, then LF, so that a
// literal % in the text cannot be read as the start of an escape it did not
// write. The percent step was missing here until 2026-08-29.
//
// It is not hypothetical: this tool puts request URLs in its error text and
// those carry percent-escapes of their own - ?group=%2Fci - which were handed
// to the runner raw.
func TestAnnotationEscapingFollowsTheRunnersOrder(t *testing.T) {
	for _, c := range []struct{ name, in, want string }{
		{"a percent from a URL survives as a percent",
			"HTTP 404 on ?group=%2Fci", "HTTP 404 on ?group=%252Fci"},
		{"a newline becomes one escape, not a re-encoded one",
			"first\nsecond", "first%0Asecond"},
		{"a carriage return is encoded too",
			"first\r\nsecond", "first%0D%0Asecond"},
		{"text that already looks like an escape is not decoded by accident",
			"literal %0A here", "literal %250A here"},
		{"ordinary text is untouched",
			"the credential was rejected", "the credential was rejected"},
	} {
		if got := escapeAnnotation(c.in); got != c.want {
			t.Errorf("%s:\n  in   %q\n  got  %q\n  want %q", c.name, c.in, got, c.want)
		}
	}
}

// The failure the ORDER prevents, stated on its own so a future reordering is
// unmistakable rather than a subtle diff: encoding the newline before the
// percent produces %250A, which the runner renders as the literal text "%0A"
// instead of a line break.
func TestEncodingTheNewlineFirstWouldBreakIt(t *testing.T) {
	wrongOrder := strings.ReplaceAll("a\nb", "\n", "%0A")
	wrongOrder = strings.ReplaceAll(wrongOrder, "%", "%25")
	if wrongOrder == escapeAnnotation("a\nb") {
		t.Fatal("the two orders agree, so this test proves nothing - check escapeAnnotation")
	}
	if wrongOrder != "a%250Ab" {
		t.Errorf("the wrong order produced %q, expected the mangled a%%250Ab", wrongOrder)
	}
}
