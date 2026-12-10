package main

import (
	"fmt"
	"os"
)

// How many transfers run at once.
//
// The worker pool itself lives in transfers.go, which knows the result type and
// can therefore turn a panic into a real failure. An earlier generic version
// could not, so a panicking worker left its slot at the zero value and the
// caller read it as a completed transfer.

// maxConcurrency caps what -Concurrency will accept.
//
// Past a handful of parallel transfers the limit is Nexus and the network, not
// the client, and a large number mostly produces 429s and retries. The cap is a
// guard against a typo turning into a denial of service against our own server.
const maxConcurrency = 32

// resolveConcurrency decides how many workers to run, and says so when it
// overrides what was asked for.
//
// Debug forces a single worker. Diagnostic lines from parallel workers
// interleave, and the -d- output is meant to be read top to bottom as one
// story - which is exactly what you want when something has gone wrong and
// exactly what concurrency destroys.
//
// # EVERY MESSAGE HERE GOES TO STDERR
//
// These used to print to stdout, which is the results stream that a caller
// redirects to a file expecting a table and a summary. Two of them also ignored
// -Quiet, which is documented as "results only". Both are notices about how the
// run was configured, so they belong with the rest of the diagnostics.
func resolveConcurrency(want int, debugging bool, quiet bool) int {
	// Both ends of the clamp say so. The low end used to be silent while the
	// high end warned, so -Concurrency 0 - a plausible way to typo 10, and a
	// plausible way to mean "no limit" - was corrected without a word, and the
	// run just looked slow. If a flag did not do what it said, that is worth a
	// line either way.
	if want < 1 {
		fmt.Fprintf(os.Stderr,
			"   -WARNING- -Concurrency %d is below 1, using 1\n", want)
		want = 1
	}
	if want > maxConcurrency {
		fmt.Fprintf(os.Stderr,
			"   -WARNING- -Concurrency %d is above the limit, using %d\n",
			want, maxConcurrency)
		want = maxConcurrency
	}
	if debugging && want > 1 {
		fmt.Fprintf(os.Stderr,
			"   -Info-   debug is on, using 1 transfer at a time so the output stays readable\n")
		return 1
	}
	if want > 1 && !quiet {
		fmt.Fprintf(os.Stderr, "   workers: %d\n", want)
	}
	return want
}
