package main

import (
	"fmt"
	"os"
	"strings"
)

// GitHub Actions integration.
//
// All of this is inert unless GITHUB_ACTIONS is set, so nothing changes for
// anyone running the tool by hand. That is the whole design constraint: CI
// niceties must not leak into the normal output.

// inActions reports whether this is running inside a GitHub Actions job.
func inActions() bool { return os.Getenv("GITHUB_ACTIONS") == "true" }

// ghaError emits a workflow annotation.
//
// Without this a failure is one line somewhere in a long log. With it the
// message appears on the job summary and against the step, which is the
// difference between "the build failed" and "the build failed because the
// credential was rejected".
func ghaError(err error) {
	if !inActions() || err == nil {
		return
	}
	fmt.Fprintf(os.Stderr, "::error title=nxrm-xfer::%s\n", escapeAnnotation(err.Error()))
}

// escapeAnnotation encodes a message for a ::error:: workflow command.
//
// THE ORDER IS THE WHOLE POINT. The runner's own rule (actions/toolkit,
// command.ts) is % first, then CR, then LF. Encoding the newline first and the
// percent afterwards would re-encode the % of the %0A just written, so a
// two-line message arrives as the literal text %250A instead of a line break.
//
// The percent step was missing entirely until 2026-08-29, and it is not
// hypothetical here: this tool puts request URLs in its error text, and those
// carry percent-escapes of their own - a group filter reads ?group=%2Fci. That
// %2F was passed through raw for the runner to interpret.
//
// Newlines matter because Actions keeps only the first line otherwise, and the
// useful part of these messages is usually the second and third.
func escapeAnnotation(s string) string {
	s = strings.ReplaceAll(s, "%", "%25")
	s = strings.ReplaceAll(s, "\r", "%0D")
	s = strings.ReplaceAll(s, "\n", "%0A")
	return s
}

// ghaSummary appends markdown to the job summary page.
//
// The step summary is the one place in a workflow run that people actually
// read, so the decision table belongs there rather than only in the log.
// Failure to write it is ignored on purpose: a summary that cannot be written
// is not a reason to fail a transfer that already succeeded.
func ghaSummary(title, body string) {
	if !inActions() {
		return
	}
	path := os.Getenv("GITHUB_STEP_SUMMARY")
	if path == "" || body == "" {
		return
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	// Fenced rather than a markdown table: the columns are already aligned by
	// the same formatter the terminal uses, and a fence keeps them aligned
	// instead of re-wrapping them into something harder to compare.
	_, _ = fmt.Fprintf(f, "### %s\n\n```\n%s\n```\n\n", title, strings.TrimRight(body, "\n"))
}
