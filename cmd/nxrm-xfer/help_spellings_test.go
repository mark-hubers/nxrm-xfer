package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Discovery is only as strong as its first link, so every reasonable spelling
// of the help surfaces must open the door with exit 0.
//
// `nxrm-xfer --help` used to fall through to "unknown command" and exit 2 -
// the single most common first move a human or an AI agent makes against an
// unknown binary, ending in what looks like a broken tool.
func TestEveryHelpSpellingOpensTheDoor(t *testing.T) {
	bin := buildBinary(t)

	cases := []struct {
		arg  string
		want string // a string the surface must contain
	}{
		{"-h", "move files to and from Nexus"},
		{"--help", "move files to and from Nexus"},
		{"-help", "move files to and from Nexus"},
		{"help", "move files to and from Nexus"},
		{"-HowItWorks", "hashes both ends"},
		{"--how-it-works", "hashes both ends"},
		{"howitworks", "hashes both ends"},
		{"-AiHelp", "AI/agent briefing"},
		{"--ai-help", "AI/agent briefing"},
		{"--aihelp", "AI/agent briefing"},
		{"aihelp", "AI/agent briefing"},
		{"-Examples", "real, working examples"},
		{"--examples", "real, working examples"},
		{"examples", "real, working examples"},
		{"-ExitCodes", "Exit codes"},
		{"--exit-codes", "Exit codes"},
		{"exitcodes", "Exit codes"},
		// Version, in every spelling fingers actually type. Mark asked "does
		// it support -v or -version?" on 2026-09-03; it did, but nothing
		// pinned it - a working answer with no test is one refactor from a
		// wrong answer. A test build has no release tag stamped in, so the
		// line reads "nxrm-xfer dev (...)" - pin THAT, not "v": the first
		// version of this case pinned the release spelling and failed on
		// every build the test can actually make.
		{"-Version", "nxrm-xfer dev"},
		{"-version", "nxrm-xfer dev"},
		{"--version", "nxrm-xfer dev"},
		{"-v", "nxrm-xfer dev"},
		{"-V", "nxrm-xfer dev"},
		{"version", "nxrm-xfer dev"},
	}
	for _, c := range cases {
		t.Run(c.arg, func(t *testing.T) {
			stdout, stderr, code := run(t, bin, nil, c.arg)
			if code != exitOK {
				t.Errorf("%q exited %d, want 0", c.arg, code)
			}
			if !strings.Contains(stdout+stderr, c.want) {
				t.Errorf("%q did not print the surface (missing %q)", c.arg, c.want)
			}
		})
	}
}

// "tag -h" used to take "-h" AS THE VERB and die with "tag -h needs a tag
// name", exit 1 - the exact discovery move -AiHelp tells people to make,
// answered with the exit code reserved for server faults. Found by an
// outside review that typed it. Help before the verb is help, exit 0; a
// genuinely missing verb is bad arguments, exit 2.
func TestTagHelpIsHelpAndMissingVerbIsUsage(t *testing.T) {
	bin := buildBinary(t)

	for _, arg := range []string{"-h", "--help", "help"} {
		stdout, stderr, code := run(t, bin, nil, "tag", arg)
		if code != exitOK {
			t.Errorf("tag %s exited %d, want 0\n%s%s", arg, code, stdout, stderr)
		}
		if !strings.Contains(stdout, "apply") || !strings.Contains(stdout, "unapply") {
			t.Errorf("tag %s did not list the verbs:\n%s", arg, stdout)
		}
	}

	_, _, code := run(t, bin, nil, "tag")
	if code != exitUsage {
		t.Errorf("bare 'tag' exited %d, want %d (bad arguments)", code, exitUsage)
	}
	_, _, code = run(t, bin, nil, "tag", "get")
	if code != exitUsage {
		t.Errorf("'tag get' with no name exited %d, want %d", code, exitUsage)
	}
}

// README.md's example block is a COPY of what -Examples prints, and a copy
// can drift - the living-doc CI extraction covers the binary's output, not
// the document. This closes that hole: every command line in the README's
// example fences (column 0, "nxrm-xfer ...") must appear verbatim in the
// binary's own -Examples output, and vice versa.
func TestReadmeExamplesMatchTheBinary(t *testing.T) {
	bin := buildBinary(t)
	stdout, _, code := run(t, bin, nil, "-Examples")
	if code != exitOK {
		t.Fatalf("-Examples exited %d", code)
	}
	// The binary prints ITS OWN name in every example - people rename their
	// copy, and the printed commands must be pasteable as-is. The test
	// binary is called nxrm-test (nxrm-test.exe on Windows), while README
	// carries the canonical name once for all platforms - so normalise the
	// test binary's own name back to the canonical one before comparing.
	self := filepath.Base(bin)
	var printed []string
	for _, l := range strings.Split(stdout, "\n") {
		if strings.HasPrefix(l, "      "+self+" ") {
			line := strings.Replace(strings.TrimSpace(l), self+" ", "nxrm-xfer ", 1)
			printed = append(printed, line)
		}
	}

	readme, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	var documented []string
	for _, l := range strings.Split(string(readme), "\n") {
		if strings.HasPrefix(l, "nxrm-xfer ") {
			documented = append(documented, strings.TrimSpace(l))
		}
	}

	if len(printed) < 6 {
		t.Fatalf("only %d command lines extracted from -Examples - the format moved", len(printed))
	}
	for _, p := range printed {
		if !slices.Contains(documented, p) {
			t.Errorf("-Examples prints a line README does not carry:\n  %s", p)
		}
	}
	for _, d := range documented {
		if !slices.Contains(printed, d) {
			t.Errorf("README carries an example line the binary does not print:\n  %s", d)
		}
	}
}

// The normaliser must never swallow a real command or a stray word - "pusj"
// has to stay an unknown command, not become help.
func TestHelpNormalisationDoesNotEatRealWords(t *testing.T) {
	for _, arg := range []string{
		"push", "pull", "find", "whoami", "promote", "tag", "server", "pusj", "-Anonymous",
	} {
		if got := helpTopic(arg); got != "" {
			t.Errorf("helpTopic(%q) = %q, want nothing", arg, got)
		}
	}
}
