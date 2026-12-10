package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A REAL 401, routed all the way through to the exit code.
//
// Exit 3 is documented as "no credential, or Nexus rejected it". The rejection
// half was honoured on two request paths out of eleven: a wrong password on a
// push failed at GetRepository - the first call the command makes - and exited
// 1, "something unexpected".
//
// It survived a fix and two reviews because the test that asserted exit 3 built
// the error by hand and handed it to the summary. That proves the mapping and
// nothing about whether any command produces the error in the first place. This
// one starts a server that says 401 and reads the process's exit code.
//
// The distinction matters to whoever is on call: exit 1 sends them looking for
// a broken server, and exit 3 tells them to check the credential.
func TestARealRejectionExitsThree(t *testing.T) {
	bin := buildBinary(t)

	// Says 401 to everything, like a server with a bad credential would.
	srv := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
		}))
	defer srv.Close()

	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "thing.jar"),
		[]byte("bytes"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Every command below makes its FIRST server call on a different code path,
	// which is exactly how the gap hid: fixing the paged loops left the rest.
	cases := []struct {
		name string
		args []string
	}{
		{"push", []string{"push",
			"-RepositoryName", "r", "-RepositoryPath", "area",
			"-LocalSource", src}},
		{"pull one asset", []string{"pull",
			"-RepositoryName", "r", "-RepositoryPathOrFile", "/area/thing.jar",
			"-LocalTarget", t.TempDir()}},
		{"pull recursive", []string{"pull",
			"-RepositoryName", "r", "-RepositoryPathOrFile", "/area",
			"-LocalTarget", t.TempDir(), "-Recurse"}},
		// find names the flag -Path, not -RepositoryPathOrFile.
		{"find", []string{"find",
			"-RepositoryName", "r", "-Path", "/area/thing.jar"}},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			args := append([]string{c.args[0],
				"-RepoServerUrl", srv.URL, "-Anonymous"}, c.args[1:]...)
			_, stderr, code := run(t, bin, nil, args...)

			if code != exitAuth {
				t.Errorf("a 401 exited %d, want %d (%q)", code, exitAuth, stderr)
			}
		})
	}
}

// The control: a server that is genuinely broken must NOT claim a credential
// problem, or the code stops carrying information.
func TestAServerFaultDoesNotLookLikeARejection(t *testing.T) {
	bin := buildBinary(t)

	srv := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		}))
	defer srv.Close()

	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "thing.jar"),
		[]byte("bytes"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, stderr, code := run(t, bin, nil, "push",
		"-RepoServerUrl", srv.URL, "-RepositoryName", "r", "-RepositoryPath", "area",
		"-LocalSource", src, "-Anonymous", "-Retry", "1")

	if code == exitAuth {
		t.Errorf("a 500 was reported as a credential problem: %q", stderr)
	}
	if code == exitOK {
		t.Errorf("a server returning 500 reported success: %q", stderr)
	}
}

// A 403 is the other half of the same sentence: the credential was accepted and
// is not allowed to do this. Same exit code, because the fix is the same - look
// at the credential, not at the server.
func TestAForbiddenAlsoExitsThree(t *testing.T) {
	bin := buildBinary(t)

	srv := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusForbidden)
		}))
	defer srv.Close()

	_, stderr, code := run(t, bin, nil, "find",
		"-RepoServerUrl", srv.URL, "-RepositoryName", "r",
		"-Path", "/area/thing.jar", "-Anonymous")

	if code != exitAuth {
		t.Errorf("a 403 exited %d, want %d (%q)", code, exitAuth, stderr)
	}
	// It must not be mistaken for "asked and answered, it is not there".
	if !strings.Contains(strings.ToLower(stderr), "reject") {
		t.Errorf("the error does not say the credential was rejected: %q", stderr)
	}
}

// WHOAMI MUST NOT BLAME THE URL FOR A CREDENTIAL IT JUST SAID WAS REFUSED.
//
// Measured 2026-08-29 with a fake Nexus: anonymous refused (401 on the
// repository list) and the named repository absent (404). whoami printed
//
//	auth   : -ERROR-  anonymous access is not allowed here
//	repo   : -ERROR-  myrepo: repository "myrepo": HTTP 404
//
// and exited 1 - which -AiHelp documents as "the server did not answer as a
// Nexus (check the URL, not the credential)". It had just said, on the line
// above, that the credential was refused. Exit 3 is that answer.
//
// It matters more here than anywhere else: whoami is the command the docs tell
// people and agents to run FIRST when anything auth-shaped fails, so a wrong
// code here sends every later step down the wrong road. Once the door is shut a
// repository lookup cannot diagnose anything anyway - a 404 there may only mean
// the credential cannot see it.
func TestWhoamiReportsTheCredentialWhenTheCredentialWasRefused(t *testing.T) {
	bin := buildBinary(t)

	// A real Nexus that says no to anonymous, and has no such repository.
	srv := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, "/repositories/") {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.WriteHeader(http.StatusUnauthorized)
		}))
	defer srv.Close()

	_, stderr, code := run(t, bin, nil, "whoami",
		"-RepoServerUrl", srv.URL, "-Anonymous",
		"-RepositoryName", "myrepo", "-Retry", "1")

	if code != exitAuth {
		t.Errorf("a refused credential exited %d, want %d - that code tells the\n"+
			"reader to check the URL instead of the credential:\n%s",
			code, exitAuth, stderr)
	}
}

// The control, and the reason the early return exists at all: when auth PASSED,
// a bad repository name is its own problem and must NOT be reported as a
// credential failure. Collapsing both into exit 3 would send someone to rotate
// a working password over a typo.
func TestWhoamiDoesNotBlameTheCredentialWhenAuthPassed(t *testing.T) {
	bin := buildBinary(t)

	srv := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, "/repositories/") {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[{"name":"real","format":"raw","type":"hosted"}]`))
		}))
	defer srv.Close()

	_, stderr, code := run(t, bin, nil, "whoami",
		"-RepoServerUrl", srv.URL, "-Anonymous",
		"-RepositoryName", "myrepo", "-Retry", "1")

	if code == exitAuth {
		t.Errorf("a missing repository was reported as a credential problem: %q", stderr)
	}
	if code == exitOK {
		t.Errorf("a missing repository reported success: %q", stderr)
	}
}

// A MISSPELLED SUBCOMMAND IS A BAD ARGUMENT, NOT A SERVER FAULT.
//
// "tag aply" exited 1, which -AiHelp documents as "something unexpected -
// server fault, network, a bug". So a typo sent a script, or a person, looking
// at Nexus. Exit 2 is the documented answer for bad arguments and every other
// argument error in the tool already uses it.
//
// Driven through the real binary rather than by calling the function, because
// the defect was in how the error reached exitCodeFor, not in the message.
func TestAnUnknownTagSubcommandIsExitTwo(t *testing.T) {
	bin := buildBinary(t)

	// No server is needed: this must fail on the ARGUMENT, before any request.
	// An unreachable URL proves that - if it ever reaches the network, the code
	// would be 1 for a different and much less obvious reason.
	_, stderr, code := run(t, bin, nil, "tag", "aply", "some-tag",
		"-RepoServerUrl", "http://127.0.0.1:1", "-Anonymous", "-Retry", "1")

	if code != exitUsage {
		t.Errorf("an unknown tag subcommand exited %d, want %d - exit 1 tells the\n"+
			"reader to go and check the server for what is a spelling mistake:\n%s",
			code, exitUsage, stderr)
	}
	if !strings.Contains(stderr, "unknown tag subcommand") {
		t.Errorf("the message does not name the problem:\n%s", stderr)
	}
}
