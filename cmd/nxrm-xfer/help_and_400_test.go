package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Nexus's 400-with-"Not authorized" body must exit 3, end to end.
//
// Found by a live mixed-file test, not by review: an anonymous push at a repo
// that requires a login came back HTTP 400 with the body
// [{"id":"*","message":"Not authorized for requested path '...'"}] and the
// run exited 1 - "something unexpected" - while the server was refusing
// authorization in as many words. Nexus puts its content-selector and
// privilege refusals on a 400, not a 401.
func TestANexus400NotAuthorizedExitsThree(t *testing.T) {
	bin := buildBinary(t)

	mux := http.NewServeMux()
	mux.HandleFunc("/service/rest/v1/repositories/", func(w http.ResponseWriter, r *http.Request) {
		if _, err := w.Write([]byte(`{"name":"r","format":"raw","type":"hosted"}`)); err != nil {
			t.Errorf("write: %v", err)
		}
	})
	mux.HandleFunc("/service/rest/v1/search/assets", func(w http.ResponseWriter, r *http.Request) {
		if _, err := w.Write([]byte(`{"items":[]}`)); err != nil {
			t.Errorf("write: %v", err)
		}
	})
	mux.HandleFunc("/service/rest/v1/components", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		if _, err := w.Write([]byte(
			`[{"id":"*","message":"Not authorized for requested path '/x/one.txt'"}]`)); err != nil {
			t.Errorf("write: %v", err)
		}
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "one.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, stderr, code := run(t, bin, nil, "push",
		"-RepoServerUrl", srv.URL, "-RepositoryName", "r", "-RepositoryPath", "x",
		"-LocalSource", src, "-Anonymous")

	if code != exitAuth {
		t.Errorf("a 400 Not-authorized exited %d, want %d: %s", code, exitAuth, stderr)
	}
}

// The control: an ordinary 400 - a genuinely malformed request - must NOT be
// promoted to a credential problem, or exit 3 stops meaning anything.
func TestAnOrdinary400IsNotACredentialProblem(t *testing.T) {
	bin := buildBinary(t)

	mux := http.NewServeMux()
	mux.HandleFunc("/service/rest/v1/repositories/", func(w http.ResponseWriter, r *http.Request) {
		if _, err := w.Write([]byte(`{"name":"r","format":"raw","type":"hosted"}`)); err != nil {
			t.Errorf("write: %v", err)
		}
	})
	mux.HandleFunc("/service/rest/v1/search/assets", func(w http.ResponseWriter, r *http.Request) {
		if _, err := w.Write([]byte(`{"items":[]}`)); err != nil {
			t.Errorf("write: %v", err)
		}
	})
	mux.HandleFunc("/service/rest/v1/components", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		if _, err := w.Write([]byte(
			`[{"id":"*","message":"Repository does not allow updating assets"}]`)); err != nil {
			t.Errorf("write: %v", err)
		}
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "one.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, stderr, code := run(t, bin, nil, "push",
		"-RepoServerUrl", srv.URL, "-RepositoryName", "r", "-RepositoryPath", "x",
		"-LocalSource", src, "-Anonymous")

	if code == exitAuth {
		t.Errorf("an ordinary 400 was blamed on the credential: %s", stderr)
	}
	if code == exitOK {
		t.Errorf("a refused upload reported success: %s", stderr)
	}
}

// The two long help surfaces: exist, exit 0, and carry what they promise.
//
// The AI briefing is only worth shipping if it stays COMPLETE, so this pins
// the load-bearing content: every command, every exit code, every credential
// form, the debug story. A briefing that silently loses a section is worse
// than none - an agent trusts it and then meets behaviour it was never told
// about.
func TestLongHelpSurfacesAreCompleteAndExitZero(t *testing.T) {
	bin := buildBinary(t)

	t.Run("HowItWorks", func(t *testing.T) {
		stdout, _, code := run(t, bin, nil, "-HowItWorks")
		if code != exitOK {
			t.Fatalf("-HowItWorks exited %d", code)
		}
		for _, want := range []string{
			"sha256", "md5", "not when it last changed", ".part", "exit 4",
			"NOT moved", "-DisableMd5Check",
		} {
			if !strings.Contains(stdout, want) {
				t.Errorf("the story is missing %q", want)
			}
		}
	})

	t.Run("AiHelp", func(t *testing.T) {
		stdout, _, code := run(t, bin, nil, "-AiHelp")
		if code != exitOK {
			t.Fatalf("-AiHelp exited %d", code)
		}
		for _, want := range []string{
			// every command
			"push", "pull", "find", "whoami", "promote", "tag",
			// the whole exit-code contract, including tonight's find
			"0  success", "4  bytes moved", `400 "Not authorized`, "6  find only",
			// every credential form
			"NEXUS_USER", "op://", "arn:aws:secretsmanager:",
			// both credential env pairs, and the rule that they never mix
			"NXRM_XFER_USER", "NXRM_XFER_PASSWORD", "read as a PAIR",
			// the flags an agent reaches for first
			"-Dryrun", "-Recurse", "-Exclude", "-Retry", "-Debug1", "-Quiet",
			// behaviour it must know
			"context path", "Retry-After", "maven2", "-Concurrency",
			// the agent operating contract, added 2026-09-02 - the sections
			// that make -AiHelp a contract rather than a second README. A
			// briefing that silently loses one of these teaches an agent to
			// retry a refused credential or promote without a preview.
			"commonly get wrong", "Agent-safe operating order",
			"what to do NEXT", "The contract", "SHOULD NOT",
			"SERVER MUTATION", "Safe to run?", "schemaVersion",
			"server add", "NXRM_XFER_SERVER", "CASE-SENSITIVE",
			"jq -r", "-DisableChecksum", "ALREADY approved",
		} {
			if !strings.Contains(stdout, want) {
				t.Errorf("the AI briefing is missing %q", want)
			}
		}
	})

	t.Run("the short help points at both", func(t *testing.T) {
		_, stderr, _ := run(t, bin, nil, "-h")
		if !strings.Contains(stderr, "-HowItWorks") || !strings.Contains(stderr, "-AiHelp") {
			t.Errorf("-h does not mention the long surfaces:\n%s", stderr)
		}
	})
}
