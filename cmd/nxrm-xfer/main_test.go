package main

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// These test the COMPILED BINARY, not the packages.
//
// Everything else in this module tests a package in isolation, which leaves the
// parts only the binary has: flag parsing, the table, the summary line, and the
// exit code. A build box reads the exit code and a person reads the table, so
// both are load-bearing and neither had a test.
//
// A fake Nexus stands in for the server so these need no credentials and no
// network, which means they run in CI and on a laptop with no access.

// buildBinary compiles the tool for one test. Not once per suite - each
// call builds into its own TempDir - but the go build cache makes the
// repeat compiles nearly free.
func buildBinary(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "nxrm-test")
	// Windows will not run a PE the toolchain did not name: go build -o adds
	// no extension on its own, and this suite is the Windows CI job's whole
	// reason to exist - it must not fail on its own harness.
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	args := []string{"build", "-o", bin, "."}

	// MOST OF THIS PACKAGE'S BEHAVIOUR IS TESTED THROUGH A SEPARATELY COMPILED
	// BINARY, AND go test -cover CANNOT SEE ANY OF IT.
	//
	// The child is a different process, so the parent's instrumentation never
	// runs. Measured 2026-08-29: plain go test ./... -cover reported 25.8% for
	// package main while the exit-code contract, the flag parsing, the GitHub
	// Actions output and the whole push/pull surface were all being exercised -
	// by this binary. A number that low reads as "barely tested" and is simply
	// measuring the wrong process.
	//
	// go build -cover instruments the binary itself, and it writes its counters
	// to GOCOVERDIR on exit. run() passes the suite's environment through, so
	// the child inherits the directory with nothing further to wire.
	//
	// Opt-in by setting GOCOVERDIR, so the ordinary go test stays fast and
	// unchanged. CI sets it; see the coverage step in ci.yml.
	if os.Getenv("GOCOVERDIR") != "" {
		args = []string{"build", "-cover", "-covermode", "atomic", "-o", bin, "."}
	}

	cmd := exec.CommandContext(ctx, "go", args...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building the binary: %v\n%s", err, out)
	}
	return bin
}

// run executes the binary with a timeout, so a hang fails the test rather than
// stalling the suite forever.
func run(t *testing.T, bin string, env []string, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	return runIn(t, bin, "", env, args...)
}

// setHome points os.UserHomeDir at dir on every platform: it reads HOME on
// Unix and USERPROFILE on Windows.
func setHome(t *testing.T, dir string) {
	t.Helper()
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
}

// runIn is run from a chosen working directory, for the cases where a
// ./.nxrm-xfer.conf in that directory is the thing under test. "" keeps
// the suite's own directory.
func runIn(t *testing.T, bin, dir string, env []string, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	// The binary detects GitHub Actions from the environment and changes its
	// output. Passing the suite's own environment through meant the tests
	// behaved differently when the SUITE ran on Actions - and the binary
	// under test would write annotations into the real job.
	//
	// NXRM_XFER_USER / NXRM_XFER_PASSWORD win over NEXUS_* as a pair, so one
	// exported in the shell running the suite would silently replace the
	// NEXUS_* credential every older test sets on purpose.
	base := make([]string, 0, len(os.Environ()))
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "GITHUB_ACTIONS=") ||
			strings.HasPrefix(kv, "GITHUB_STEP_SUMMARY=") ||
			strings.HasPrefix(kv, "NXRM_XFER_USER=") ||
			strings.HasPrefix(kv, "NXRM_XFER_PASSWORD=") {
			continue
		}
		base = append(base, kv)
	}
	cmd.Env = append(base, env...)
	var so, se strings.Builder
	cmd.Stdout = &so
	cmd.Stderr = &se
	err := cmd.Run()

	if ctx.Err() == context.DeadlineExceeded {
		t.Fatalf("the binary did not exit within 30s: %v %v", bin, args)
	}
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatalf("running the binary: %v", err)
	}
	return so.String(), se.String(), code
}

// fakeNexus serves one asset and accepts uploads, recording what it received.
//
// The upload counter is atomic because the http server handles each request on
// its own goroutine, and the test resets the counter between runs while a
// connection from the previous run may still be in flight. Racing on a plain
// int here does not just trip the detector - it makes the count wrong, which is
// the one thing this fake is for.
func fakeNexus(t *testing.T, format string, assets map[string]string, uploads *atomic.Int64) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	var mu sync.Mutex

	// The LIST endpoint, no trailing slash - what CheckAuth asks. Without
	// this, ServeMux 301'd the request to the per-name handler below, which
	// answered with an OBJECT where a list belongs; the parse failed quietly
	// and whoami's "can see N repositories" branch was never exercised.
	mux.HandleFunc("/service/rest/v1/repositories", func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewEncoder(w).Encode([]map[string]string{
			{"name": "r", "format": format, "type": "hosted"},
		}); err != nil {
			t.Errorf("encoding: %v", err)
		}
	})

	mux.HandleFunc("/service/rest/v1/repositories/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/service/rest/v1/repositories/")
		if err := json.NewEncoder(w).Encode(map[string]string{
			"name": name, "format": format, "type": "hosted",
		}); err != nil {
			t.Errorf("encoding: %v", err)
		}
	})

	mux.HandleFunc("/service/rest/v1/search/assets", func(w http.ResponseWriter, r *http.Request) {
		type asset struct {
			Path        string            `json:"path"`
			DownloadURL string            `json:"downloadUrl"`
			FileSize    int64             `json:"fileSize"`
			Checksum    map[string]string `json:"checksum"`
		}
		out := struct {
			Items []asset `json:"items"`
		}{}
		mkAsset := func(path, body string) asset {
			return asset{
				Path: path, DownloadURL: "http://" + r.Host + "/dl" + path,
				FileSize: int64(len(body)),
				Checksum: map[string]string{"md5": md5hex(body)},
			}
		}

		if name := r.URL.Query().Get("name"); name != "" {
			// An exact lookup, which is what FindAsset does.
			mu.Lock()
			body, ok := assets[name]
			mu.Unlock()
			if ok {
				out.Items = append(out.Items, mkAsset(name, body))
			}
		} else {
			// A LISTING, which is what ListAssetsUnder does: everything in the
			// repository, filtered client-side. Sorted so the response order is
			// stable between runs.
			mu.Lock()
			paths := make([]string, 0, len(assets))
			for p := range assets {
				paths = append(paths, p)
			}
			sort.Strings(paths)
			for _, p := range paths {
				out.Items = append(out.Items, mkAsset(p, assets[p]))
			}
			mu.Unlock()
		}
		if err := json.NewEncoder(w).Encode(out); err != nil {
			t.Errorf("encoding: %v", err)
		}
	})

	mux.HandleFunc("/dl/", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		body, ok := assets[strings.TrimPrefix(r.URL.Path, "/dl")]
		mu.Unlock()
		if ok {
			if _, err := w.Write([]byte(body)); err != nil {
				t.Errorf("writing: %v", err)
			}
			return
		}
		http.NotFound(w, r)
	})

	// Uploads are REGISTERED, not just counted.
	//
	// A real Nexus serves back what it accepted, and push now re-reads the
	// asset to verify it. A fake that swallows writes cannot test a
	// read-after-write - it reports every upload as missing.
	mux.HandleFunc("/service/rest/v1/components", func(w http.ResponseWriter, r *http.Request) {
		if uploads != nil {
			uploads.Add(1)
		}
		if err := r.ParseMultipartForm(32 << 20); err == nil {
			dir := r.FormValue("raw.directory")
			name := r.FormValue("raw.asset1.filename")
			if f, _, err := r.FormFile("raw.asset1"); err == nil {
				defer func() { _ = f.Close() }()
				body, _ := io.ReadAll(io.LimitReader(f, 1<<20))
				if name != "" {
					p := "/" + strings.Trim(dir, "/") + "/" + name
					mu.Lock()
					assets[p] = string(body)
					mu.Unlock()
				}
			}
		}
		w.WriteHeader(http.StatusNoContent)
	})

	return httptest.NewServer(mux)
}

// md5hex is a test helper: the fake Nexus has to advertise a checksum the tool
// will accept, so it computes the same one the tool computes locally.
func md5hex(s string) string {
	return fmt.Sprintf("%x", md5.Sum([]byte(s)))
}

// The credential contract split three ways on 2026-09-02, Mark's call:
// reads with NOTHING provided default to anonymous the way curl does; a
// credential that was PROVIDED but is incomplete or broken still fails hard
// (the quiet-downgrade protection this test originally existed for); and
// writes never default to anonymous at all.
func TestCredentialDefaults(t *testing.T) {
	bin := buildBinary(t)
	srv := fakeNexus(t, "raw", map[string]string{"/area/thing.jar": "x"}, nil)
	defer srv.Close()

	t.Run("a read with nothing provided proceeds anonymously, and says so", func(t *testing.T) {
		dir := t.TempDir()
		_, stderr, code := run(t, bin, []string{"NEXUS_USER=", "NEXUS_PASSWORD="},
			"pull", "-RepoServerUrl", srv.URL, "-RepositoryName", "r",
			"-RepositoryPathOrFile", "/area/thing.jar", "-LocalTarget", dir)
		if code != exitOK {
			t.Errorf("anonymous-default pull exited %d\n%s", code, stderr)
		}
		if !strings.Contains(stderr, "reading anonymously") {
			t.Errorf("the anonymous default must be said out loud on stderr: %q", stderr)
		}
	})

	t.Run("checkupdate with nothing provided reads anonymously too", func(t *testing.T) {
		// The update path is a pure read, and its whole point is the
		// credential-less cron. v1.0.7 exited 3 here, found live during the
		// v1.0.8 published-to-published proof: -CheckUpdate demanded a
		// credential that -SelfUpdate's own use case does not have.
		_, stderr, code := run(t, bin, []string{"NEXUS_USER=", "NEXUS_PASSWORD="},
			"checkupdate", "-RepoServerUrl", srv.URL, "-RepositoryName", "r")
		if code == exitAuth {
			t.Errorf("credential-less checkupdate exited %d (the credential code)\n%s", code, stderr)
		}
		if !strings.Contains(stderr, "reading anonymously") {
			t.Errorf("the anonymous default must be said out loud on stderr: %q", stderr)
		}
	})

	t.Run("a PROVIDED but incomplete credential still fails hard", func(t *testing.T) {
		// An account with no password from anywhere is a provided credential
		// that cannot be used - the exact case that must NEVER quietly
		// downgrade to anonymous, because the run would look green under the
		// wrong identity.
		_, _, code := run(t, bin, []string{"NEXUS_USER=someone", "NEXUS_PASSWORD="},
			"pull", "-RepoServerUrl", srv.URL, "-RepositoryName", "r",
			"-RepositoryPathOrFile", "/area/thing.jar", "-LocalTarget", t.TempDir())
		if code != exitAuth {
			t.Errorf("an unusable provided credential exited %d, want %d - "+
				"downgrading it to anonymous is the failure this guards", code, exitAuth)
		}
	})

	t.Run("a password with no account is PROVIDED, and fails hard", func(t *testing.T) {
		// The first version of the anonymous-default split got exactly this
		// wrong: NEXUS_PASSWORD=secret whoami read anonymously and exited 0
		// - secret material provided, ignored, false green. Measured by a
		// Outside review 2026-09-02. Both spellings pinned.
		for name, env := range map[string][]string{
			"via NEXUS_PASSWORD": {"NEXUS_USER=", "NEXUS_PASSWORD=secret"},
			"via -Password":      {"NEXUS_USER=", "NEXUS_PASSWORD="},
		} {
			args := []string{"pull", "-RepoServerUrl", srv.URL, "-RepositoryName", "r",
				"-RepositoryPathOrFile", "/area/thing.jar", "-LocalTarget", t.TempDir()}
			if name == "via -Password" {
				args = append(args, "-Password", "secret")
			}
			_, stderr, code := run(t, bin, env, args...)
			if code != exitAuth {
				t.Errorf("%s: exit %d, want %d - a lone password must never "+
					"downgrade to anonymous\n%s", name, code, exitAuth, stderr)
			}
			if strings.Contains(stderr, "reading anonymously") {
				t.Errorf("%s: the run claimed anonymous despite a provided password", name)
			}
		}
	})

	t.Run("env account plus flag password works together", func(t *testing.T) {
		// The env fallback used to overwrite BOTH ref and pw, so this exact
		// combination lost the flag password and died "no password given".
		// The fake accepts any basic auth, so exit 0 proves the pair was
		// actually sent.
		_, stderr, code := run(t, bin, []string{"NEXUS_USER=someone", "NEXUS_PASSWORD="},
			"pull", "-RepoServerUrl", srv.URL, "-RepositoryName", "r",
			"-RepositoryPathOrFile", "/area/thing.jar", "-LocalTarget", t.TempDir(),
			"-Password", "secret")
		if code != exitOK {
			t.Errorf("env user + flag password exited %d\n%s", code, stderr)
		}
	})

	t.Run("a write with nothing provided still refuses", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		_, stderr, code := run(t, bin, []string{"NEXUS_USER=", "NEXUS_PASSWORD="},
			"push", "-RepoServerUrl", srv.URL, "-RepositoryName", "r",
			"-RepositoryPath", "area", "-LocalSource", dir)
		if code != exitAuth {
			t.Errorf("a credential-less push exited %d, want %d - anonymous "+
				"writing is never what anyone means", code, exitAuth)
		}
		if !strings.Contains(stderr, "NEXUS_USER") {
			t.Errorf("the error does not say what is missing: %q", stderr)
		}
	})
}

// The short forms, Mark's design 2026-09-02: pull REPO PATH [LOCAL] and the
// merged pull REPO/PATH [LOCAL] - unambiguous because a repository name can
// never contain a slash. LOCAL is curl -o shaped: an existing directory means
// into it, anything else is the exact output filename. Flags interleave
// freely with positionals and win on conflict. All proven live against the
// real server the day they were built; these pin the same shapes against the
// fake so they cannot regress without a red build.
func TestPullPositionalForms(t *testing.T) {
	bin := buildBinary(t)
	const body = "positional bytes"
	srv := fakeNexus(t, "raw", map[string]string{"/area/thing.jar": body}, nil)
	defer srv.Close()

	read := func(p string) string {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("expected file missing: %v", err)
		}
		return string(b)
	}

	t.Run("REPO PATH", func(t *testing.T) {
		dir := t.TempDir()
		_, stderr, code := run(t, bin, nil, "pull",
			"-RepoServerUrl", srv.URL, "r", "/area/thing.jar",
			"-LocalTarget", dir, "-Anonymous")
		if code != exitOK {
			t.Fatalf("exit %d\n%s", code, stderr)
		}
		if read(filepath.Join(dir, "thing.jar")) != body {
			t.Error("wrong bytes landed")
		}
	})

	t.Run("merged REPO/PATH, flags after positionals still parse", func(t *testing.T) {
		dir := t.TempDir()
		_, stderr, code := run(t, bin, nil, "pull",
			"-RepoServerUrl", srv.URL, "r/area/thing.jar",
			"-LocalTarget", dir, "-Anonymous", "-Quiet")
		if code != exitOK {
			t.Fatalf("exit %d\n%s", code, stderr)
		}
		if read(filepath.Join(dir, "thing.jar")) != body {
			t.Error("wrong bytes landed")
		}
	})

	t.Run("LOCAL names the output file exactly, curl -o style", func(t *testing.T) {
		dir := t.TempDir()
		out := filepath.Join(dir, "renamed.bin")
		_, stderr, code := run(t, bin, nil, "pull",
			"-RepoServerUrl", srv.URL, "r/area/thing.jar", out, "-Anonymous")
		if code != exitOK {
			t.Fatalf("exit %d\n%s", code, stderr)
		}
		if read(out) != body {
			t.Error("the renamed output file did not receive the bytes")
		}
	})

	t.Run("LOCAL that is an existing directory means into it", func(t *testing.T) {
		dir := t.TempDir()
		_, stderr, code := run(t, bin, nil, "pull",
			"-RepoServerUrl", srv.URL, "r/area/thing.jar", dir, "-Anonymous")
		if code != exitOK {
			t.Fatalf("exit %d\n%s", code, stderr)
		}
		if read(filepath.Join(dir, "thing.jar")) != body {
			t.Error("the file did not land inside the named directory")
		}
	})

	t.Run("a conflicting duplicate is refused, never silently outvoted", func(t *testing.T) {
		_, _, code := run(t, bin, nil, "pull",
			"-RepoServerUrl", srv.URL, "-RepositoryName", "other",
			"r/area/thing.jar", "-Anonymous")
		if code != exitUsage {
			t.Errorf("exit %d, want %d", code, exitUsage)
		}
	})

	t.Run("positional LOCAL against explicit -LocalTarget is refused too", func(t *testing.T) {
		// The first version applied the positional and silently ignored the
		// flag - the tool wrote somewhere other than where an explicit flag
		// said, overwriting a local file with exit 0. Measured by the same
		// review that caught the password downgrade.
		_, stderr, code := run(t, bin, nil, "pull",
			"-RepoServerUrl", srv.URL, "r/area/thing.jar", "mine.txt",
			"-LocalTarget", t.TempDir(), "-Anonymous")
		if code != exitUsage {
			t.Errorf("exit %d, want %d - an explicit flag must never be "+
				"silently outvoted\n%s", code, exitUsage, stderr)
		}
	})

	t.Run("a dash-leading output name works after --", func(t *testing.T) {
		dir := t.TempDir()
		out := filepath.Join(dir, "-dash.bin")
		_, stderr, code := run(t, bin, nil, "pull",
			"-RepoServerUrl", srv.URL, "-Anonymous", "r/area/thing.jar", "--", out)
		if code != exitOK {
			t.Fatalf("exit %d\n%s", code, stderr)
		}
		if read(out) != body {
			t.Error("the dash-named output file did not receive the bytes")
		}
	})
}

// requireSchemaVersion1 pins the compatibility version on a -Json document.
// It bumps only when a stable field changes meaning - a test failure here is
// somebody changing the contract without meaning to.
func requireSchemaVersion1(t *testing.T, doc map[string]any) {
	t.Helper()
	if v, ok := doc["schemaVersion"].(float64); !ok || v != 1 {
		t.Errorf("schemaVersion = %v, want 1", doc["schemaVersion"])
	}
}

// -Json is a machine contract: one JSON document on stdout and nothing else
// there, stable state names, exit codes unchanged. Added for CI at Mark's
// call after a cold external review asked for it; -AiHelp used to promise
// the OPPOSITE ("there is no JSON output mode"), so this test is also what
// keeps the new promise from silently rotting.
func TestJsonOutputIsPureAndStable(t *testing.T) {
	bin := buildBinary(t)
	const body = "json bytes"
	srv := fakeNexus(t, "raw", map[string]string{"/area/thing.jar": body}, nil)
	defer srv.Close()

	parse := func(stdout string) map[string]any {
		var doc map[string]any
		// Decoding the WHOLE stdout is the purity assertion: one stray
		// header line and this fails.
		if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
			t.Fatalf("stdout is not one pure JSON document: %v\n%q", err, stdout)
		}
		// Every document this test parses carries the pin, so a command
		// that forgets to stamp schemaVersion fails here, not in a CI job.
		requireSchemaVersion1(t, doc)
		return doc
	}
	state := func(doc map[string]any) string {
		files := doc["files"].([]any)
		return files[0].(map[string]any)["state"].(string)
	}

	dir := t.TempDir()
	stdout, _, code := run(t, bin, nil, "pull",
		"-RepoServerUrl", srv.URL, "r/area/thing.jar", "-LocalTarget", dir,
		"-Anonymous", "-Json")
	if code != exitOK {
		t.Fatalf("exit %d", code)
	}
	if got := state(parse(stdout)); got != "transferred" {
		t.Errorf("fresh pull state %q, want transferred", got)
	}

	// Same pull again: the skip must be visible as data, not prose.
	stdout, _, code = run(t, bin, nil, "pull",
		"-RepoServerUrl", srv.URL, "r/area/thing.jar", "-LocalTarget", dir,
		"-Anonymous", "-Json")
	if code != exitOK {
		t.Fatalf("skip exit %d", code)
	}
	doc := parse(stdout)
	if got := state(doc); got != "skipped" {
		t.Errorf("repeat pull state %q, want skipped", got)
	}
	if doc["summary"].(map[string]any)["bytesNotMoved"].(float64) == 0 {
		t.Error("the skip saved bytes and the summary does not say so")
	}

	// Dry run: would-transfer, dryRun flag set, and still exit 0.
	stdout, _, code = run(t, bin, nil, "pull",
		"-RepoServerUrl", srv.URL, "r/area/thing.jar",
		"-LocalTarget", t.TempDir(), "-Anonymous", "-Json", "-Dryrun")
	if code != exitOK {
		t.Fatalf("dryrun exit %d", code)
	}
	doc = parse(stdout)
	if got := state(doc); got != "would-transfer" {
		t.Errorf("dryrun state %q, want would-transfer", got)
	}
	if doc["dryRun"] != true {
		t.Error("the document does not carry dryRun: true")
	}

	// push -Json too - the other command that renders a table.
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "up.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	stdout, _, code = run(t, bin, nil, "push",
		"-RepoServerUrl", srv.URL, "-RepositoryName", "r", "-RepositoryPath", "area",
		"-LocalSource", src, "-Anonymous", "-Json")
	if code != exitOK {
		t.Fatalf("push exit %d", code)
	}
	doc = parse(stdout)
	if doc["command"] != "push" || state(doc) != "transferred" {
		t.Errorf("push document wrong: command=%v state=%v", doc["command"], state(doc))
	}

	// find -Json: a document on BOTH verdicts, exit code unchanged.
	stdout, _, code = run(t, bin, nil, "find",
		"-RepoServerUrl", srv.URL, "r/area/thing.jar", "-Anonymous", "-Json")
	if code != exitOK {
		t.Fatalf("find(found) exit %d", code)
	}
	doc = parse(stdout)
	if doc["found"] != true || state(doc) != "found" {
		t.Errorf("find(found) document wrong: %v", doc)
	}
	stdout, _, code = run(t, bin, nil, "find",
		"-RepoServerUrl", srv.URL, "r/area/absent.jar", "-Anonymous", "-Json")
	if code != exitNotFound {
		t.Fatalf("find(absent) exit %d, want %d - the exit code is still the verdict", code, exitNotFound)
	}
	doc = parse(stdout)
	if doc["found"] != false || len(doc["files"].([]any)) != 0 {
		t.Errorf("find(absent) must still emit a parseable document: %v", doc)
	}

	// whoami -Json: the verdict as data, and the stderr audit trail must
	// SURVIVE JSON mode - the first version implied -Quiet, which silenced
	// the anonymous-identity note and progress in exactly the mode built
	// for CI. Measured by an outside review: valid document, empty stderr.
	var stderr string
	stdout, stderr, code = run(t, bin, []string{"NEXUS_USER=", "NEXUS_PASSWORD="},
		"whoami", "-RepoServerUrl", srv.URL, "-Json")
	if code != exitOK {
		t.Fatalf("whoami -Json exit %d\n%s", code, stderr)
	}
	doc = parse(stdout)
	if doc["command"] != "whoami" || doc["authenticated"] != true {
		t.Errorf("whoami document wrong: %v", doc)
	}
	if !strings.Contains(stderr, "reading anonymously") {
		t.Error("-Json silenced the anonymous-identity note on stderr - " +
			"the audit line CI depends on")
	}

	// promote still refuses -Json rather than emitting an empty stdout.
	_, _, code = run(t, bin, nil, "promote",
		"-Repository", "a", "-To", "b", "-Json")
	if code != exitUsage {
		t.Errorf("promote -Json exited %d, want %d", code, exitUsage)
	}
}

func TestBinaryPullSkipsAndSaysSo(t *testing.T) {
	bin := buildBinary(t)
	const body = "the artifact bytes"
	srv := fakeNexus(t, "raw", map[string]string{"/area/thing.jar": body}, nil)
	defer srv.Close()

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "thing.jar"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	stdout, _, code := run(t, bin, nil, "pull",
		"-RepoServerUrl", srv.URL, "-RepositoryName", "r",
		"-RepositoryPathOrFile", "/area/thing.jar", "-LocalTarget", dir, "-Anonymous")

	if code != 0 {
		t.Errorf("exit %d on a successful skip", code)
	}
	// The table and the summary are what a person reads. Assert on both.
	if !strings.Contains(stdout, "Download?") {
		t.Errorf("no table in the output: %q", stdout)
	}
	if !strings.Contains(stdout, "Skipped: 1") {
		t.Errorf("the summary did not report the skip: %q", stdout)
	}
	if !strings.Contains(stdout, "not moved") {
		t.Error("the summary did not report bytes saved, which is the point of the tool")
	}
}

func TestBinaryDebugGoesToStderrOnly(t *testing.T) {
	bin := buildBinary(t)
	const body = "payload"
	srv := fakeNexus(t, "raw", map[string]string{"/area/thing.jar": body}, nil)
	defer srv.Close()

	stdout, stderr, _ := run(t, bin, nil, "pull",
		"-RepoServerUrl", srv.URL, "-RepositoryName", "r",
		"-RepositoryPathOrFile", "/area/thing.jar", "-LocalTarget", t.TempDir(),
		"-Anonymous", "-Debug2")

	// The whole reason debug is on stderr: redirecting results to a file must
	// not capture diagnosis.
	if strings.Contains(stdout, "-d-") || strings.Contains(stdout, "-d2-") {
		t.Errorf("debug leaked into stdout: %q", stdout)
	}
	if !strings.Contains(stderr, "-d2-") {
		t.Error("no debug on stderr with -Debug2")
	}
	// And no credential, even at the loudest level.
	if strings.Contains(stderr, "Authorization") {
		t.Error("an auth header reached the debug output")
	}
}

func TestBinaryQuietPrintsNoTable(t *testing.T) {
	bin := buildBinary(t)
	srv := fakeNexus(t, "raw", map[string]string{"/area/thing.jar": "x"}, nil)
	defer srv.Close()

	stdout, _, _ := run(t, bin, nil, "pull",
		"-RepoServerUrl", srv.URL, "-RepositoryName", "r",
		"-RepositoryPathOrFile", "/area/thing.jar", "-LocalTarget", t.TempDir(),
		"-Anonymous", "-Quiet")

	if strings.Contains(stdout, "Download?") {
		t.Errorf("-Quiet still printed the table: %q", stdout)
	}
	// The summary must survive: -Quiet means less noise, not no answer.
	if !strings.Contains(stdout, "Downloaded:") {
		t.Errorf("-Quiet suppressed the result as well as the table: %q", stdout)
	}
}

func TestBinaryPushExcludeAndDryRun(t *testing.T) {
	bin := buildBinary(t)
	var uploads atomic.Int64
	srv := fakeNexus(t, "raw", map[string]string{}, &uploads)
	defer srv.Close()

	src := t.TempDir()
	for _, n := range []string{"keep.txt", "skip.log", "also.log"} {
		if err := os.WriteFile(filepath.Join(src, n), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// -Dryrun must upload NOTHING, whatever else it says. What it says is
	// asserted in dryrun_test.go; here the exit code still must be success.
	_, _, code := run(t, bin, nil, "push",
		"-RepoServerUrl", srv.URL, "-RepositoryName", "r", "-RepositoryPath", "area",
		"-LocalSource", src, "-Anonymous", "-Dryrun")
	if n := uploads.Load(); n != 0 {
		t.Errorf("-Dryrun performed %d upload(s)", n)
	}
	if code != exitOK {
		t.Errorf("the dry run exited %d", code)
	}

	// -Exclude twice, so the repeatable form is exercised.
	uploads.Store(0)
	stdout, _, code := run(t, bin, nil, "push",
		"-RepoServerUrl", srv.URL, "-RepositoryName", "r", "-RepositoryPath", "area",
		"-LocalSource", src, "-Anonymous", "-Exclude", "*.log", "-Exclude", "nothing.xyz")
	if code != exitOK {
		t.Errorf("the excluded push exited %d", code)
	}
	if n := uploads.Load(); n != 1 {
		t.Errorf("uploaded %d file(s), want 1 - two .log files should have been excluded", n)
	}
	if !strings.Contains(stdout, "Uploaded: 1") {
		t.Errorf("summary did not report one upload: %q", stdout)
	}
}

// -LocalSource naming ONE FILE, not a directory. -AiHelp and HOWTO promised
// "a file or tree" from the start, and the file half had NEVER worked: the
// push root was the file itself, so the relative math computed ".." and the
// run died with "<file> is outside <file>" - found 2026-09-02 by an external
// review that ran it instead of reading it. The root is now the file's
// parent, and the file must land at exactly -RepositoryPath/<basename>.
func TestPushOneFileNamedAsLocalSource(t *testing.T) {
	bin := buildBinary(t)
	var uploads atomic.Int64
	srv := fakeNexus(t, "raw", map[string]string{}, &uploads)
	defer srv.Close()

	src := t.TempDir()
	// A sibling that must NOT be swept up: only the named file goes.
	for _, n := range []string{"only-this.txt", "not-this.txt"} {
		if err := os.WriteFile(filepath.Join(src, n), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	stdout, stderr, code := run(t, bin, nil, "push",
		"-RepoServerUrl", srv.URL, "-RepositoryName", "r", "-RepositoryPath", "area",
		"-LocalSource", filepath.Join(src, "only-this.txt"), "-Anonymous")
	if code != exitOK {
		t.Fatalf("pushing one file by name exited %d\nstdout: %s\nstderr: %s",
			code, stdout, stderr)
	}
	if n := uploads.Load(); n != 1 {
		t.Errorf("uploaded %d file(s), want exactly 1 - the sibling must not come along", n)
	}
	if !strings.Contains(stdout, "area/only-this.txt") {
		t.Errorf("the file did not land at -RepositoryPath/<name>:\n%s", stdout)
	}
	if strings.Contains(stdout, "not-this.txt") {
		t.Errorf("the sibling file was touched:\n%s", stdout)
	}
}

func TestBinaryUnknownCommandFails(t *testing.T) {
	bin := buildBinary(t)
	_, stderr, code := run(t, bin, nil, "sideways")
	if code == 0 {
		t.Error("an unknown command exited 0")
	}
	if !strings.Contains(stderr, "sideways") {
		t.Errorf("the error does not name the bad command: %q", stderr)
	}
}

// -UserName must beat NEXUS_USER when both are present. The fallback order
// is one comment in credentials() and nothing else - a refactor that
// reversed it would authenticate as the wrong account and every existing
// test would stay green, because they only ever set one source at a time.
func TestUserNameFlagBeatsTheEnvironment(t *testing.T) {
	bin := buildBinary(t)

	// Accepts exactly the FLAG's account; the environment's account gets a
	// 401 like any other wrong credential.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "flag-user" || pass != "flag-pw" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/service/rest/v1/repositories" {
			if err := json.NewEncoder(w).Encode([]map[string]string{
				{"name": "r", "format": "raw", "type": "hosted"},
			}); err != nil {
				t.Errorf("encoding: %v", err)
			}
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	stdout, stderr, code := run(t, bin,
		[]string{"NEXUS_USER=env-user", "NEXUS_PASSWORD=env-pw"},
		"whoami", "-RepoServerUrl", srv.URL,
		"-UserName", "flag-user", "-Password", "flag-pw")

	if code != 0 {
		t.Fatalf("the flag credential did not win over the environment: exit %d\n%s\n%s",
			code, stdout, stderr)
	}
}

// One worker's 503 must be retried without disturbing the other workers,
// and the run must end 0 with every file uploaded. The retry policy and
// the concurrent loop each have their own tests; this is the seam between
// them, where a lost retry would mark a partial push as success.
func TestARetriedWorkerUnderConcurrencyStillDelivers(t *testing.T) {
	bin := buildBinary(t)
	fake := fakeNexus(t, "raw", map[string]string{}, nil)
	defer fake.Close()

	// A thin front that 503s the FIRST upload attempt of b.txt and forwards
	// everything else to the real fake untouched.
	var mu sync.Mutex
	tripped := false
	var posts atomic.Int64
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("reading body: %v", err)
		}
		if r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/service/rest/v1/components") {
			posts.Add(1)
			if bytes.Contains(body, []byte("b.txt")) {
				mu.Lock()
				first := !tripped
				tripped = true
				mu.Unlock()
				if first {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
			}
		}
		req, err := http.NewRequestWithContext(r.Context(), r.Method,
			fake.URL+r.URL.RequestURI(), bytes.NewReader(body))
		if err != nil {
			t.Errorf("building forward request: %v", err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		req.Header = r.Header.Clone()
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Errorf("forwarding: %v", err)
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		defer func() { _ = resp.Body.Close() }()
		for k, vs := range resp.Header {
			for _, v := range vs {
				w.Header().Add(k, v)
			}
		}
		w.WriteHeader(resp.StatusCode)
		if _, err := io.Copy(w, resp.Body); err != nil {
			t.Errorf("copying response: %v", err)
		}
	}))
	defer front.Close()

	src := t.TempDir()
	for _, name := range []string{"a.txt", "b.txt", "c.txt"} {
		if err := os.WriteFile(filepath.Join(src, name), []byte("payload-"+name), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	stdout, stderr, code := run(t, bin, nil, "push",
		"-RepoServerUrl", front.URL, "-RepositoryName", "r",
		"-RepositoryPath", "area", "-LocalSource", src,
		"-Anonymous", "-Concurrency", "3", "-Retry", "2")

	if code != 0 {
		t.Fatalf("a retried 503 under concurrency exited %d\n%s\n%s", code, stdout, stderr)
	}
	// Three files plus exactly one retried attempt.
	if got := posts.Load(); got != 4 {
		t.Errorf("upload attempts = %d, want 4 (three files + one retry)", got)
	}
}
