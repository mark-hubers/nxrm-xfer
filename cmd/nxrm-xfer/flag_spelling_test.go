package main

import (
	"flag"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

// Flags are spelled -RepositoryName here, and most command-line tools spell
// the same thing --repository-name. Both are accepted, in any case, with one
// dash or two: the same forgiveness helpTopic already gives the help words.
// The spelling in the help and in every existing script keeps working.
func TestCanonicalFlagsAcceptsEitherSpelling(t *testing.T) {
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.String("RepositoryName", "", "")
	fs.String("Path", "", "")
	fs.Bool("Recurse", false, "")

	cases := []struct {
		name     string
		in, want []string
	}{
		{"the documented spelling is left as it is",
			[]string{"-RepositoryName", "r"}, []string{"-RepositoryName", "r"}},
		{"two dashes, lower case, dashed words",
			[]string{"--repository-name", "r"}, []string{"-RepositoryName", "r"}},
		{"value joined with =",
			[]string{"--repository-name=r"}, []string{"-RepositoryName=r"}},
		{"one dash, all lower case",
			[]string{"-repositoryname", "r"}, []string{"-RepositoryName", "r"}},
		{"upper case",
			[]string{"--REPOSITORY-NAME", "r"}, []string{"-RepositoryName", "r"}},
		{"a VALUE that looks like a flag is not touched",
			[]string{"--path", "--recurse"}, []string{"-Path", "--recurse"}},
		{"a value joined with = keeps its own dashes and case",
			[]string{"--path=--Some-Dir"}, []string{"-Path=--Some-Dir"}},
		{"a switch takes no value, so the next word is its own",
			[]string{"--recurse", "--path", "p"}, []string{"-Recurse", "-Path", "p"}},
		{"positionals pass through",
			[]string{"repo", "some/path", "--recurse"}, []string{"repo", "some/path", "-Recurse"}},
		{"nothing after -- is rewritten",
			[]string{"--recurse", "--", "--path"}, []string{"-Recurse", "--", "--path"}},
		{"an unknown flag is left for the parser to refuse by name",
			[]string{"--no-such-flag"}, []string{"--no-such-flag"}},
		{"a lone dash is a positional",
			[]string{"-"}, []string{"-"}},
		{"three dashes is a typo, left for the parser to refuse",
			[]string{"---RepositoryName", "r"}, []string{"---RepositoryName", "r"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := canonicalFlags(fs, c.in); !slices.Equal(got, c.want) {
				t.Errorf("canonicalFlags(%q)\n   got  %q\n   want %q", c.in, got, c.want)
			}
		})
	}
}

// Two flags whose names differ only by case or dashes cannot both be reached
// by a forgiving spelling, so neither is guessed: each keeps its exact name.
func TestCanonicalFlagsNeverGuessesBetweenTwoFlags(t *testing.T) {
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Bool("Dry-Run", false, "")
	fs.Bool("DryRun", false, "")

	if got := canonicalFlags(fs, []string{"--dry-run"}); !slices.Equal(got, []string{"--dry-run"}) {
		t.Errorf("an ambiguous spelling was rewritten to %q", got)
	}
}

// The same thing through the built binary, on a real command. The server is
// a stand-in that answers every request at once with 404 and counts them. A
// flag that was not understood is exit 2 before any request, so a request
// arriving is the proof the whole command line was accepted.
func TestBinaryAcceptsDashedLowerCaseFlags(t *testing.T) {
	bin := buildBinary(t)
	setHome(t, t.TempDir())
	env := []string{"NXRM_XFER_SERVER=", "NXRM_XFER_CONF=", "NXRM_XFER_PROXY=",
		"NXRM_XFER_USER=", "NXRM_XFER_PASSWORD=", "NEXUS_USER=", "NEXUS_PASSWORD=",
		"NO_PROXY=127.0.0.1", "HTTPS_PROXY=", "HTTP_PROXY="}

	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		http.NotFound(w, nil)
	}))
	defer srv.Close()

	for _, args := range [][]string{
		{"find", "-RepositoryName", "r", "-Path", "p", "-RepoServerUrl", srv.URL},
		{"find", "--repository-name", "r", "--path", "p", "--repo-server-url", srv.URL},
		{"find", "r", "p", "--recurse", "--repo-server-url=" + srv.URL},
	} {
		before := hits.Load()
		stdout, stderr, code := run(t, bin, env, args...)
		out := stdout + stderr
		if code == exitUsage || strings.Contains(out, "flag provided but not defined") {
			t.Errorf("%q was refused as a usage error (exit %d):\n%s", args, code, out)
		}
		if hits.Load() == before {
			t.Errorf("%q sent no request to the server it named (exit %d):\n%s", args, code, out)
		}
	}
}
