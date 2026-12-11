package main

import (
	"flag"
	"io"
	"strings"
	"testing"
	"time"
)

// `-IndexWait 5` was refused with "parse error" and nothing else, ahead of
// the whole flag list. The number was fine. It had no unit. The refusal
// now says so, for every flag that takes a length of time.
func TestATimeWithNoUnitIsRefusedWithTheReason(t *testing.T) {
	bin := buildBinary(t)

	for _, args := range [][]string{
		{"promote", "-Repository", "a", "-To", "b", "-Group", "/x", "-IndexWait", "5"},
		{"pull", "-RepositoryName", "r", "-RepositoryPathOrFile", "x", "-StallTimeout", "30"},
		{"pull", "-RepositoryName", "r", "-RepositoryPathOrFile", "x", "--retry-max-wait", "10"},
	} {
		_, stderr, code := run(t, bin, nil, args...)
		if code != exitUsage {
			t.Errorf("%v: exit %d, want %d", args, code, exitUsage)
		}
		if !strings.Contains(stderr, "needs a unit") {
			first, _, _ := strings.Cut(stderr, "\n")
			t.Errorf("%v: the refusal does not say a unit is needed: %q", args, first)
		}
	}
}

// The positive control: a time with a unit, and a bare 0, still parse to the
// same values as before.
func TestATimeWithAUnitStillParses(t *testing.T) {
	cases := map[string]time.Duration{
		"5s": 5 * time.Second, "2m": 2 * time.Minute, "1m30s": 90 * time.Second,
		"250ms": 250 * time.Millisecond, "0": 0, "0s": 0,
	}
	for text, want := range cases {
		fs := flag.NewFlagSet("t", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		got := time.Hour
		durationVar(fs, &got, "Wait", time.Hour, "how long")
		if err := fs.Parse([]string{"-Wait", text}); err != nil {
			t.Errorf("%q was refused: %v", text, err)
			continue
		}
		if got != want {
			t.Errorf("%q parsed to %s, want %s", text, got, want)
		}
	}

	// And the default is kept when the flag is not typed.
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	got := time.Duration(0)
	durationVar(fs, &got, "Wait", 90*time.Second, "how long")
	if err := fs.Parse(nil); err != nil || got != 90*time.Second {
		t.Errorf("default: got %s, err %v, want 1m30s", got, err)
	}
}
