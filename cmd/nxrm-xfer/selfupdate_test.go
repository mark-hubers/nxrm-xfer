package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/mark-hubers/nxrm-xfer/internal/nexus"
)

// STRING COMPARISON IS WRONG AND THE FAILURE IS SILENT.
//
// "v1.0.10" sorts BELOW "v1.0.9" as text, so the tenth patch release would
// never be offered as an update and nobody would see an error - the tool would
// simply say "up to date" forever.
func TestVersionOrdering(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
		why  string
	}{
		{"v1.0.2", "v1.0.1", 1, "ordinary newer"},
		{"v1.0.1", "v1.0.2", -1, "ordinary older"},
		{"v1.0.2", "v1.0.2", 0, "equal"},
		{"v1.0.10", "v1.0.9", 1, "TEN is newer than NINE - the string-compare trap"},
		{"v1.10.0", "v1.9.0", 1, "same trap in the minor position"},
		{"v2.0.0", "v1.99.99", 1, "major wins"},
		{"v1.1", "v1.0.9", 1, "short version still orders"},
		{"v1.0.1", "v1.0.1-rc1", 1, "a release beats its own prerelease"},
		{"v1.0.1-rc1", "v1.0.1", -1, "and the reverse"},
		{"v1.0.1-rc2", "v1.0.1-rc1", 1, "prereleases order among themselves"},
	} {
		if got := compareVersions(c.a, c.b); got != c.want {
			t.Errorf("compareVersions(%q,%q) = %d, want %d (%s)", c.a, c.b, got, c.want, c.why)
		}
	}
}

// SHA256SUMS is "<digest>  <name>", and the name may carry a leading * for
// binary mode. A missing line must be an error, never a silent skip of
// verification.
func TestChecksumParsing(t *testing.T) {
	sums := "aaa  nxrm-xfer-linux-amd64\nbbb  *nxrm-xfer-darwin-arm64\n"

	if got, err := checksumFor(sums, "nxrm-xfer-linux-amd64"); err != nil || got != "aaa" {
		t.Errorf("plain name: got %q err %v", got, err)
	}
	if got, err := checksumFor(sums, "nxrm-xfer-darwin-arm64"); err != nil || got != "bbb" {
		t.Errorf("star-prefixed name: got %q err %v", got, err)
	}
	if _, err := checksumFor(sums, "nxrm-xfer-windows-amd64.exe"); err == nil {
		t.Error("a name with NO line was accepted - verification would be skipped")
	}
}

// A FAILED REPLACE MUST LEAVE A WORKING BINARY. That matters more than the
// update succeeding: the worst outcome is a machine with no usable tool.
func TestReplaceSelfIsAtomicAndPreservesMode(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "nxrm-xfer")
	if err := os.WriteFile(exe, []byte("OLD BINARY"), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := replaceSelf(exe, []byte("NEW BINARY"), 0o755); err != nil {
		t.Fatalf("replaceSelf: %v", err)
	}

	got, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "NEW BINARY" {
		t.Errorf("content is %q, want the new bytes", got)
	}

	// Executable, or the update has bricked the install just as effectively as
	// deleting it.
	//
	// UNIX ONLY. Windows has no execute bit - os.Chmod there only toggles
	// read-only, so 0o755 lands as -rw-rw-rw- and this assertion fails on a
	// file that is perfectly runnable. Windows decides executability by the
	// .exe extension, which replaceSelf preserves because it writes to the
	// SAME path. Measured on the CI runner: the test failed with
	// "not executable: -rw-rw-rw-" while the binary itself was fine.
	info, err := os.Stat(exe)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o111 == 0 {
		t.Errorf("the replacement is not executable: %v", info.Mode())
	}

	// No debris in the directory beyond the binary itself. On Windows a .old
	// survives until the next run by design; everywhere else it must not.
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".nxrm-xfer-new-") {
			t.Errorf("a temp file was left behind: %s", e.Name())
		}
	}
}

// cleanOldBinary must be silent and safe when there is nothing to clean - it
// runs at EVERY startup, and a tool that refuses to start over a stray file
// would be far worse than the untidiness.
func TestCleanOldBinaryIsHarmlessWhenThereIsNothing(t *testing.T) {
	cleanOldBinary()
	cleanOldBinary()
}

// The asset name must match what the release actually publishes, or every
// update fails with "this platform is not published" on a platform that is.
func TestAssetNameMatchesPublishedNames(t *testing.T) {
	name := assetNameForThisPlatform()
	if !strings.HasPrefix(name, "nxrm-xfer-") {
		t.Errorf("unexpected asset name: %s", name)
	}
	if strings.Contains(name, "windows") && !strings.HasSuffix(name, ".exe") {
		t.Errorf("the windows asset must end in .exe: %s", name)
	}
	if !strings.Contains(name, "windows") && strings.HasSuffix(name, ".exe") {
		t.Errorf("only windows carries .exe: %s", name)
	}
}

// A CORRUPTED DOWNLOAD MUST BE REFUSED, NOT INSTALLED.
//
// This is the entire reason the bytes are held in memory and checksummed
// BEFORE anything touches the running binary. A server that serves the wrong
// bytes - a proxy rewriting the payload, a truncated body, a half-uploaded
// release - must leave the existing install untouched.
//
// Driven against a fake Nexus that serves a correct SHA256SUMS and a body that
// does not match it.
func TestACorruptedDownloadIsRefused(t *testing.T) {
	const good = "THE REAL BINARY BYTES"
	sum := sha256.Sum256([]byte(good))
	sums := hex.EncodeToString(sum[:]) + "  " + assetNameForThisPlatform() + "\n"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/search/assets"):
			w.Header().Set("Content-Type", "application/json")
			// One asset per request, whichever was asked for.
			name := r.URL.Query().Get("name")
			if name == "" {
				_, _ = w.Write([]byte(`{"items":[]}`))
				return
			}
			_, _ = fmt.Fprintf(w,
				`{"items":[{"path":%q,"downloadUrl":%q}]}`,
				name, "http://"+r.Host+"/dl"+name)
		case strings.HasSuffix(r.URL.Path, "/SHA256SUMS"):
			_, _ = io.WriteString(w, sums)
		default:
			// The wrong bytes. Same length class, different content.
			_, _ = io.WriteString(w, "TAMPERED BINARY BYTES")
		}
	}))
	defer srv.Close()

	c := nexus.New(srv.URL, "", "")
	src := updateSource{Repository: "r", Prefix: "/tools/nxrm-xfer"}

	_, err := downloadAndVerify(context.Background(), c, src, "v9.9.9", assetNameForThisPlatform())
	if err == nil {
		t.Fatal("a body that does not match SHA256SUMS was ACCEPTED - it would have " +
			"been written over the running binary")
	}
	if !strings.Contains(err.Error(), "checksum mismatch") {
		t.Errorf("the error does not name the cause: %v", err)
	}
	if !strings.Contains(err.Error(), "Nothing was replaced") {
		t.Errorf("the error does not say the install is untouched: %v", err)
	}
}

// THROUGH THE COMPILED BINARY, not in-process, and that is the point.
//
// The unit tests above exercise compareVersions, checksumFor and replaceSelf
// directly - which proves the logic and measures NOTHING in the gated coverage
// number. That gate uses binary-instrumented coverage: it watches the
// SEPARATELY COMPILED binary the black-box tests exec, so an in-process test
// contributes zero to it, however good it is.
//
// Adding selfupdate.go without a black-box test therefore dropped package main
// from 67% to 51% and failed the gate - correctly. This is the test that was
// missing, and it proves things the unit tests cannot: the flags parse, the
// command dispatches, the connection flags apply, and the exit code is right.
func TestCheckUpdateThroughTheBinary(t *testing.T) {
	bin := buildBinary(t)

	// A fake Nexus holding two releases. Only the marker files matter here:
	// findNewest keys on <version>/SHA256SUMS.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "/search/assets") {
			_, _ = io.WriteString(w, `{"items":[
				{"path":"/tools/nxrm-xfer/v1.0.1/SHA256SUMS","downloadUrl":"http://x/1"},
				{"path":"/tools/nxrm-xfer/v1.0.9/SHA256SUMS","downloadUrl":"http://x/9"},
				{"path":"/tools/nxrm-xfer/v1.0.10/SHA256SUMS","downloadUrl":"http://x/10"}
			]}`)
			return
		}
		_, _ = io.WriteString(w, `[]`)
	}))
	defer srv.Close()

	stdout, stderr, code := run(t, bin, nil, "-CheckUpdate",
		"-RepoServerUrl", srv.URL, "-Anonymous", "-Retry", "1",
		"-RepositoryName", "r", "-RepositoryPath", "/tools/nxrm-xfer")

	// ALWAYS exit 0. "An update exists" is not a failure, and a nonzero code
	// would break every pipeline that runs this as a courtesy check.
	if code != exitOK {
		t.Errorf("-CheckUpdate exited %d, want 0\n%s%s", code, stdout, stderr)
	}
	// v1.0.10 must win over v1.0.9 - the string-compare trap, end to end.
	if !strings.Contains(stdout, "v1.0.10") {
		t.Errorf("newest is not v1.0.10; string ordering would pick v1.0.9:\n%s", stdout)
	}
}

// A RENAMED copy must talk about itself by its real name. People rename the
// downloaded nxrm-xfer-<os>-<arch> to whatever they like, and a printed
// command naming a file that is not on the machine cannot be pasted. The
// self-update mechanics are rename-safe by construction (assets are picked
// by GOOS/GOARCH, the replacement lands on os.Executable()); this pins the
// OUTPUT side: -Examples and the -CheckUpdate hint follow the invoked name.
func TestARenamedBinarySpeaksItsOwnName(t *testing.T) {
	built := buildBinary(t)
	zap := filepath.Join(t.TempDir(), "zap")
	if runtime.GOOS == "windows" {
		zap += ".exe"
	}
	data, err := os.ReadFile(built)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(zap, data, 0o755); err != nil {
		t.Fatal(err)
	}

	stdout, _, code := run(t, zap, nil, "-Examples")
	if code != exitOK {
		t.Fatalf("-Examples exited %d", code)
	}
	want := "      " + filepath.Base(zap) + " "
	if !strings.Contains(stdout, want) {
		t.Errorf("-Examples does not use the invoked name %q:\n%s",
			filepath.Base(zap), stdout)
	}
	if strings.Contains(stdout, "      nxrm-xfer ") {
		t.Errorf("-Examples still prints the canonical name for a renamed copy")
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "/search/assets") {
			_, _ = io.WriteString(w, `{"items":[
				{"path":"/tools/nxrm-xfer/v99.0.0/SHA256SUMS","downloadUrl":"http://x/99"}
			]}`)
			return
		}
		_, _ = io.WriteString(w, `[]`)
	}))
	defer srv.Close()
	stdout, _, code = run(t, zap, nil, "-CheckUpdate",
		"-RepoServerUrl", srv.URL, "-Anonymous", "-Retry", "1",
		"-RepositoryName", "r", "-RepositoryPath", "/tools/nxrm-xfer")
	if code != exitOK {
		t.Fatalf("-CheckUpdate exited %d", code)
	}
	if !strings.Contains(stdout, filepath.Base(zap)+" -SelfUpdate") {
		t.Errorf("the update hint does not name the invoked binary:\n%s", stdout)
	}
}

// A release folder with no SHA256SUMS is not a release, and saying "up to
// date" when the source is simply wrong would hide a misconfiguration.
func TestCheckUpdateWithNoReleasesIsAnError(t *testing.T) {
	bin := buildBinary(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"items":[]}`)
	}))
	defer srv.Close()

	_, stderr, code := run(t, bin, nil, "-CheckUpdate",
		"-RepoServerUrl", srv.URL, "-Anonymous", "-Retry", "1",
		"-RepositoryName", "r", "-RepositoryPath", "/nothing/here")

	if code == exitOK {
		t.Errorf("an empty source reported success; a wrong path would look like 'up to date'\n%s", stderr)
	}
	if !strings.Contains(stderr, "no releases found") {
		t.Errorf("the error does not name the problem:\n%s", stderr)
	}
}

// -SelfUpdate END TO END, THROUGH THE BINARY, ON A THROWAWAY COPY.
//
// The binary replaces ITSELF, so this copies the built one somewhere temporary
// first. Replacing the shared test binary would break every test that runs
// after it - and the copy is also what proves replaceSelf works on the real
// artifact rather than on a fixture.
//
// The "new version" served here is a few bytes, not a real binary. That is
// deliberate: this test is about the download-verify-replace sequence, and a
// real 6 MB payload would make it slow without proving anything more.
func TestSelfUpdateThroughTheBinary(t *testing.T) {
	bin := buildBinary(t)

	dir := t.TempDir()
	target := filepath.Join(dir, "nxrm-xfer")
	if runtime.GOOS == "windows" {
		target += ".exe"
	}
	orig, err := os.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, orig, 0o755); err != nil {
		t.Fatal(err)
	}

	const payload = "THE NEW BINARY"
	sum := sha256.Sum256([]byte(payload))
	sums := hex.EncodeToString(sum[:]) + "  " + assetNameForThisPlatform() + "\n"

	// r.Host, NOT a captured *httptest.Server.
	//
	// The first version declared `var srv *httptest.Server` and read srv.URL
	// inside the handler. That is a DATA RACE: the handler runs on its own
	// goroutine and can serve a request before the assignment completes.
	// Caught by -race, which passed without it - the exact reason -race is a
	// CI gate here rather than an occasional thing somebody remembers to run.
	//
	// r.Host is per-request and needs no shared variable.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		base := "http://" + r.Host
		switch {
		case strings.Contains(r.URL.Path, "/search/assets"):
			w.Header().Set("Content-Type", "application/json")
			if name := r.URL.Query().Get("name"); name != "" {
				_, _ = fmt.Fprintf(w, `{"items":[{"path":%q,"downloadUrl":%q}]}`,
					name, base+"/dl"+name)
				return
			}
			// The listing findNewest walks.
			_, _ = fmt.Fprintf(w,
				`{"items":[{"path":"/t/v9.9.9/SHA256SUMS","downloadUrl":%q}]}`,
				base+"/dl/t/v9.9.9/SHA256SUMS")
		case strings.HasSuffix(r.URL.Path, "SHA256SUMS"):
			_, _ = io.WriteString(w, sums)
		default:
			_, _ = io.WriteString(w, payload)
		}
	}))
	defer srv.Close()

	stdout, stderr, code := run(t, target, nil, "-SelfUpdate",
		"-RepoServerUrl", srv.URL, "-Anonymous", "-Retry", "1",
		"-RepositoryName", "r", "-RepositoryPath", "/t")

	if code != exitOK {
		t.Fatalf("-SelfUpdate exited %d\n%s%s", code, stdout, stderr)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != payload {
		t.Errorf("the binary was not replaced (%d bytes)", len(got))
	}
	if !strings.Contains(stdout, "verified") {
		t.Errorf("the run did not report verifying the checksum:\n%s", stdout)
	}
}
