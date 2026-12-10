package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// The exit codes that matter most, proven from OUTSIDE the process.
//
// Exit 4 - "bytes moved but the checksum did not match afterwards" - was
// asserted only by handing a hand-built Summary to verdict(). That proves the
// mapping and nothing else: the links between a push result and that summary
// were untested, so deleting the case that turns a verify failure into
// StateFailed would have left every test green while exit 4 became documented
// and unreachable. That exact bug existed once before, for the same reason.
//
// These tests run the real binary against a server that misbehaves in the
// precise way each exit code describes, and read the code the process died
// with. Nothing in between is assumed.

// corruptingNexus accepts an upload and STORES DIFFERENT BYTES, like a
// truncating proxy or a disk fault would. Stateful: the asset is absent before
// the upload and present - wrong - afterwards, which is what makes this a
// verify failure on a new file rather than the stale-index overwrite case
// (that one is deliberately tolerated, and has its own tests).
func corruptingNexus(t *testing.T) *httptest.Server {
	t.Helper()
	var mu sync.Mutex
	stored := map[string]string{}

	mux := http.NewServeMux()
	mux.HandleFunc("/service/rest/v1/repositories/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/service/rest/v1/repositories/")
		if err := json.NewEncoder(w).Encode(map[string]string{
			"name": name, "format": "raw", "type": "hosted"}); err != nil {
			t.Errorf("encoding: %v", err)
		}
	})
	mux.HandleFunc("/service/rest/v1/components", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(32 << 20); err == nil {
			dir := r.FormValue("raw.directory")
			name := r.FormValue("raw.asset1.filename")
			if f, _, err := r.FormFile("raw.asset1"); err == nil {
				defer func() { _ = f.Close() }()
				body, _ := io.ReadAll(io.LimitReader(f, 1<<20))
				mu.Lock()
				// The corruption: what lands is not what was sent.
				stored["/"+strings.Trim(dir, "/")+"/"+name] = string(body) + "TRUNCATED"
				mu.Unlock()
			}
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/service/rest/v1/search/assets", func(w http.ResponseWriter, r *http.Request) {
		type asset struct {
			Path     string            `json:"path"`
			Checksum map[string]string `json:"checksum"`
		}
		out := struct {
			Items []asset `json:"items"`
		}{}
		mu.Lock()
		if body, ok := stored[r.URL.Query().Get("name")]; ok {
			out.Items = append(out.Items, asset{
				Path:     r.URL.Query().Get("name"),
				Checksum: map[string]string{"md5": md5hex(body)},
			})
		}
		mu.Unlock()
		if err := json.NewEncoder(w).Encode(out); err != nil {
			t.Errorf("encoding: %v", err)
		}
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// A push whose bytes the server mangled must exit 4, end to end.
func TestPushThatVerifiesWrongExitsFour(t *testing.T) {
	bin := buildBinary(t)
	srv := corruptingNexus(t)

	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "thing.jar"),
		[]byte("the artifact bytes"), 0o644); err != nil {
		t.Fatal(err)
	}

	stdout, stderr, code := run(t, bin, nil, "push",
		"-RepoServerUrl", srv.URL, "-RepositoryName", "r", "-RepositoryPath", "area",
		"-LocalSource", src, "-Anonymous")

	if code != exitVerify {
		t.Errorf("a corrupted upload exited %d, want %d\nstdout:\n%s\nstderr:\n%s",
			code, exitVerify, stdout, stderr)
	}
	// The report must say what disagreed, or the code alone starts a hunt.
	if !strings.Contains(stdout+stderr, "different checksum") {
		t.Errorf("the mismatch is not named:\n%s\n%s", stdout, stderr)
	}
}

// A pull whose downloaded bytes do not match the advertised checksum must exit
// 4, and must not leave the bad file on disk.
func TestPullThatVerifiesWrongExitsFourAndKeepsNothing(t *testing.T) {
	bin := buildBinary(t)

	mux := http.NewServeMux()
	mux.HandleFunc("/service/rest/v1/repositories/", func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewEncoder(w).Encode(map[string]string{
			"name": "r", "format": "raw", "type": "hosted"}); err != nil {
			t.Errorf("encoding: %v", err)
		}
	})
	mux.HandleFunc("/service/rest/v1/search/assets", func(w http.ResponseWriter, r *http.Request) {
		// Advertises the checksum of bytes it will NOT serve.
		if err := json.NewEncoder(w).Encode(map[string]any{
			"items": []map[string]any{{
				"path":        "/area/thing.jar",
				"downloadUrl": "http://" + r.Host + "/dl/area/thing.jar",
				"fileSize":    int64(len("what the server claims")),
				"checksum":    map[string]string{"md5": md5hex("what the server claims")},
			}},
		}); err != nil {
			t.Errorf("encoding: %v", err)
		}
	})
	mux.HandleFunc("/dl/", func(w http.ResponseWriter, r *http.Request) {
		if _, err := w.Write([]byte("what it actually sends")); err != nil {
			t.Errorf("writing: %v", err)
		}
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	dir := t.TempDir()
	stdout, stderr, code := run(t, bin, nil, "pull",
		"-RepoServerUrl", srv.URL, "-RepositoryName", "r",
		"-RepositoryPathOrFile", "/area/thing.jar", "-LocalTarget", dir,
		"-Anonymous")

	if code != exitVerify {
		t.Errorf("a corrupted download exited %d, want %d\n%s\n%s",
			code, exitVerify, stdout, stderr)
	}
	// The half that protects the NEXT tool in the pipeline: nothing bad on disk.
	if _, err := os.Stat(filepath.Join(dir, "thing.jar")); err == nil {
		t.Error("the mismatched file was left on disk")
	}
	if _, err := os.Stat(filepath.Join(dir, "thing.jar.part")); err == nil {
		t.Error("the .part file was left behind")
	}
}

// An all-refused push, produced by the real refusal path rather than a
// hand-built summary.
//
// maven sidecars are the natural way to hit it: Nexus computes .md5/.sha1
// itself, so pushing them is refused per-file. A tree containing ONLY sidecars
// used to refuse everything and exit 0.
func TestPushOfOnlySidecarsAtMavenIsNotSuccess(t *testing.T) {
	bin := buildBinary(t)
	srv := fakeNexus(t, "maven2", map[string]string{}, nil)
	defer srv.Close()

	src := t.TempDir()
	dir := filepath.Join(src, "com", "example", "thing", "1.2.3")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"thing-1.2.3.jar.md5", "thing-1.2.3.jar.sha1"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("abc"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	stdout, stderr, code := run(t, bin, nil, "push",
		"-RepoServerUrl", srv.URL, "-RepositoryName", "r",
		"-LocalSource", src, "-Recurse", "-Anonymous")

	if code == exitOK {
		t.Errorf("a push that refused every file exited 0:\n%s\n%s", stdout, stderr)
	}
	if !strings.Contains(stdout+stderr, "refused") {
		t.Errorf("the refusals are not named:\n%s\n%s", stdout, stderr)
	}
}

// whoami: three honest answers, proven end to end.
//
// It used to have two, and both were wrong at the edge: -Anonymous against a
// dead or wrongly-addressed server exited 0 ("anonymous, unexpected status
// 404"), and a credentialed whoami against the same server exited 3 - blaming
// the credential for a URL problem. whoami is the command people run to
// diagnose a setup, which made it the worst place for either.
func TestWhoamiTellsServerFaultsApartFromAuthFailures(t *testing.T) {
	bin := buildBinary(t)

	status := func(code int) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(
			func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(code)
			}))
	}

	t.Run("a dead server is not an anonymous pass", func(t *testing.T) {
		srv := status(http.StatusInternalServerError)
		defer srv.Close()
		_, stderr, code := run(t, bin, nil, "whoami",
			"-RepoServerUrl", srv.URL, "-Anonymous", "-Retry", "1")
		if code == exitOK {
			t.Errorf("whoami -Anonymous passed against a 500: %q", stderr)
		}
		if code == exitAuth {
			t.Errorf("a server fault was blamed on the credential: %q", stderr)
		}
	})

	t.Run("anonymous refused is an auth answer", func(t *testing.T) {
		srv := status(http.StatusUnauthorized)
		defer srv.Close()
		stdout, _, code := run(t, bin, nil, "whoami",
			"-RepoServerUrl", srv.URL, "-Anonymous")
		if code != exitAuth {
			t.Errorf("anonymous-not-allowed exited %d, want %d", code, exitAuth)
		}
		if !strings.Contains(stdout, "anonymous access is not allowed") {
			t.Errorf("the answer does not say what was refused:\n%s", stdout)
		}
	})

	t.Run("a working server still passes", func(t *testing.T) {
		srv := fakeNexus(t, "raw", map[string]string{}, nil)
		defer srv.Close()
		stdout, stderr, code := run(t, bin, nil, "whoami",
			"-RepoServerUrl", srv.URL, "-Anonymous")
		if code != exitOK {
			t.Errorf("whoami against a healthy server exited %d: %s\n%s",
				code, stderr, stdout)
		}
		// The real branch, not the fallback: the fixture serves a one-entry
		// list, so the count must appear. "accepted" alone meant the response
		// did not parse and the test was passing on the degraded path.
		if !strings.Contains(stdout, "can see 1 repositories") {
			t.Errorf("the repository count is missing:\n%s", stdout)
		}
	})
}
