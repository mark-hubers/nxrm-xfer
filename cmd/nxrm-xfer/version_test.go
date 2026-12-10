package main

import (
	"strings"
	"testing"
)

// -v and --version print one line on stdout, the line scripts read. The
// pointer to the update check goes to stderr, so it is seen and not parsed.
func TestVersionSaysHowToSeeTheLatest(t *testing.T) {
	bin := buildBinary(t)
	for _, arg := range []string{"-v", "--version"} {
		stdout, stderr, code := run(t, bin, nil, arg)
		if code != exitOK || strings.Count(stdout, "\n") != 1 || !strings.HasPrefix(stdout, "nxrm-xfer ") {
			t.Errorf("%s: exit %d, stdout %q - want exactly the one version line", arg, code, stdout)
		}
		if !strings.Contains(stderr, "-CheckUpdate") {
			t.Errorf("%s does not point at -CheckUpdate: %q", arg, stderr)
		}
	}
}

func TestHelpShowsTheVersionOptionOnItsOwnLine(t *testing.T) {
	bin := buildBinary(t)
	stdout, stderr, _ := run(t, bin, nil, "-h")
	if out := stdout + stderr; !strings.Contains(out, "nxrm-xfer -v | --version") {
		t.Errorf("-h has no line for -v | --version")
	}
}

// The help says flag names take any case and one dash or two. The two update
// flags are picked before any flag set exists, so they need it said here.
func TestUpdateFlagsTakeTheSameSpellingsAsTheRest(t *testing.T) {
	for in, want := range map[string]string{
		"-CheckUpdate": "-CheckUpdate", "--checkupdate": "-CheckUpdate", "-checkupdate": "-CheckUpdate",
		"--check-update": "-CheckUpdate", "checkupdate": "-CheckUpdate",
		"--self-update": "-SelfUpdate", "-selfupdate": "-SelfUpdate",
		"push": "push", "PUSH": "PUSH", "-Examples": "-Examples",
	} {
		if got := canonicalCommand(in); got != want {
			t.Errorf("canonicalCommand(%q) = %q, want %q", in, got, want)
		}
	}
}
