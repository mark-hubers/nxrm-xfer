package xfer

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mark-hubers/nxrm-xfer/internal/nexus"
	"github.com/mark-hubers/nxrm-xfer/internal/retry"
)

func md5of(b []byte) string {
	s := md5.Sum(b)
	return hex.EncodeToString(s[:])
}

// serveBytes stands in for Nexus serving one asset. status lets a test make the
// server answer with something other than 200 while still sending a body -
// which is exactly how an error page ended up on disk in the PowerShell.
func serveBytes(t *testing.T, body []byte, status int) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		if _, err := w.Write(body); err != nil {
			t.Errorf("writing body: %v", err)
		}
	}))
}

func newPuller(url string) *Puller {
	return &Puller{Client: nexus.New(url, "", "")}
}

func TestPullDownloadsAndVerifies(t *testing.T) {
	body := []byte("a released artifact")
	srv := serveBytes(t, body, http.StatusOK)
	defer srv.Close()

	dir := t.TempDir()
	dest := filepath.Join(dir, "sub", "thing-1.0.jar")
	asset := &nexus.Asset{Path: "/x/thing-1.0.jar", DownloadURL: srv.URL, Checksum: nexus.Checksum{MD5: md5of(body)}}

	res, err := newPuller(srv.URL).Pull(context.Background(), asset, dest)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.Skipped || res.Failed {
		t.Fatalf("expected a download, got skipped=%v failed=%v (%s)", res.Skipped, res.Failed, res.Reason)
	}
	got, err := os.ReadFile(dest)
	if err != nil {
		t.Fatalf("reading result: %v", err)
	}
	if string(got) != string(body) {
		t.Errorf("content = %q, want %q", got, body)
	}
	// The .part file must not survive a success.
	if _, err := os.Stat(dest + ".part"); !os.IsNotExist(err) {
		t.Error(".part file left behind after a successful download")
	}
}

// A cloned target can carry thing.jar.part -> ~/.zshrc. The download is
// written to the .part name first, and opening that name by path followed
// the link and overwrote the file outside. Neither the .part name nor the
// final name may write through a link.
func TestPullNeverWritesThroughALink(t *testing.T) {
	body := []byte("a released artifact")
	srv := serveBytes(t, body, http.StatusOK)
	defer srv.Close()

	for _, linkAt := range []string{".part", ""} {
		t.Run("link at thing-1.0.jar"+linkAt, func(t *testing.T) {
			victim := filepath.Join(t.TempDir(), "victim")
			if err := os.WriteFile(victim, []byte("ORIGINAL"), 0o600); err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			dest := filepath.Join(dir, "thing-1.0.jar")
			if err := os.Symlink(victim, dest+linkAt); err != nil {
				t.Skip("symlinks unavailable here:", err)
			}
			asset := &nexus.Asset{Path: "/x/thing-1.0.jar", DownloadURL: srv.URL,
				Checksum: nexus.Checksum{MD5: md5of(body)}}

			if _, err := newPuller(srv.URL).Pull(context.Background(), asset, dest); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got, err := os.ReadFile(victim); err != nil || string(got) != "ORIGINAL" {
				t.Errorf("the file behind the link was changed: %q, %v", got, err)
			}
			if got, err := os.ReadFile(dest); err != nil || string(got) != string(body) {
				t.Errorf("dest = %q, %v, want the download", got, err)
			}
			if fi, err := os.Lstat(dest); err != nil || fi.Mode()&os.ModeSymlink != 0 {
				t.Errorf("dest is still a link, or missing: %v", err)
			}
		})
	}
}

func TestPullSkipsWhenChecksumMatches(t *testing.T) {
	body := []byte("already here")
	// The server would serve DIFFERENT bytes. If the skip does not work, the
	// content changes and the test notices - so this cannot pass by accident.
	srv := serveBytes(t, []byte("SHOULD NOT BE FETCHED"), http.StatusOK)
	defer srv.Close()

	dir := t.TempDir()
	dest := filepath.Join(dir, "thing.jar")
	if err := os.WriteFile(dest, body, 0o644); err != nil {
		t.Fatal(err)
	}

	asset := &nexus.Asset{Path: "/x/thing.jar", DownloadURL: srv.URL, Checksum: nexus.Checksum{MD5: md5of(body)}}
	res, err := newPuller(srv.URL).Pull(context.Background(), asset, dest)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !res.Skipped {
		t.Fatal("did not skip a file whose checksum already matched")
	}
	got, _ := os.ReadFile(dest)
	if string(got) != string(body) {
		t.Errorf("local file was overwritten despite the skip: %q", got)
	}
}

func TestPullDownloadsWhenChecksumDiffers(t *testing.T) {
	// The no-false-skip case. A stale local copy must be replaced.
	fresh := []byte("new content")
	srv := serveBytes(t, fresh, http.StatusOK)
	defer srv.Close()

	dir := t.TempDir()
	dest := filepath.Join(dir, "thing.jar")
	if err := os.WriteFile(dest, []byte("stale content"), 0o644); err != nil {
		t.Fatal(err)
	}

	asset := &nexus.Asset{Path: "/x/thing.jar", DownloadURL: srv.URL, Checksum: nexus.Checksum{MD5: md5of(fresh)}}
	res, err := newPuller(srv.URL).Pull(context.Background(), asset, dest)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.Skipped {
		t.Fatal("skipped a file whose checksum differed - a stale copy would persist")
	}
	got, _ := os.ReadFile(dest)
	if string(got) != string(fresh) {
		t.Errorf("content = %q, want %q", got, fresh)
	}
}

func TestPullRemovesAFileThatDoesNotVerify(t *testing.T) {
	// The server sends bytes that do not match the advertised checksum, as a
	// truncated transfer would.
	srv := serveBytes(t, []byte("truncated"), http.StatusOK)
	defer srv.Close()

	dir := t.TempDir()
	dest := filepath.Join(dir, "thing.jar")
	asset := &nexus.Asset{Path: "/x/thing.jar", DownloadURL: srv.URL, Checksum: nexus.Checksum{MD5: md5of([]byte("the whole thing"))}}

	res, err := newPuller(srv.URL).Pull(context.Background(), asset, dest)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !res.Failed {
		t.Fatal("a checksum mismatch was not reported")
	}
	// Nothing may be left under EITHER name. A corrupt file under the real name
	// is worse than none, because the next run compares against the corruption
	// and calls it current.
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Error("corrupt file left under the real name")
	}
	if _, err := os.Stat(dest + ".part"); !os.IsNotExist(err) {
		t.Error("corrupt .part file left behind")
	}
}

func TestPullRefusesToWriteAnErrorBody(t *testing.T) {
	// This is the exact PowerShell failure: Nexus answered a bad request with a
	// ValidationErrorXO body, and the script saved it under the artifact's own
	// filename and reported success.
	srv := serveBytes(t, []byte(`ValidationErrorXO{id='*', message='Asset search'}`), http.StatusBadRequest)
	defer srv.Close()

	dir := t.TempDir()
	dest := filepath.Join(dir, "thing.jar")
	asset := &nexus.Asset{Path: "/x/thing.jar", DownloadURL: srv.URL, Checksum: nexus.Checksum{MD5: md5of([]byte("real"))}}

	_, err := newPuller(srv.URL).Pull(context.Background(), asset, dest)
	if err == nil {
		t.Fatal("a non-200 response did not produce an error")
	}
	if _, statErr := os.Stat(dest); !os.IsNotExist(statErr) {
		t.Error("an error body was written to disk under the artifact filename")
	}
}

func TestPullAcceptsWhenServerOffersNoChecksum(t *testing.T) {
	// Refusing here would block a legitimate download for a format that reports
	// no md5. It must be accepted and SAID.
	body := []byte("no checksum available")
	srv := serveBytes(t, body, http.StatusOK)
	defer srv.Close()

	dir := t.TempDir()
	dest := filepath.Join(dir, "thing.jar")
	asset := &nexus.Asset{Path: "/x/thing.jar", DownloadURL: srv.URL}

	res, err := newPuller(srv.URL).Pull(context.Background(), asset, dest)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.Failed {
		t.Fatal("refused a file the server offered no checksum for")
	}
	if res.Reason == "" {
		t.Error("accepted an unverified file without saying so")
	}
	if _, err := os.Stat(dest); err != nil {
		t.Errorf("file not written: %v", err)
	}
}

func TestDryRunTouchesNothing(t *testing.T) {
	// Counting requests, not just checking for a file.
	//
	// Mutation testing caught this: with the dry-run guard removed the code
	// downloads, fails the checksum, and deletes the .part - so "no file
	// exists" is true either way and the original test could not tell a dry run
	// from a failed download. The property that actually distinguishes them is
	// that a dry run contacts the server ZERO times.
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if _, err := w.Write([]byte("payload")); err != nil {
			t.Errorf("writing body: %v", err)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	dest := filepath.Join(dir, "thing.jar")
	asset := &nexus.Asset{Path: "/x/thing.jar", DownloadURL: srv.URL, Checksum: nexus.Checksum{MD5: "deadbeef"}}

	p := newPuller(srv.URL)
	p.DryRun = true
	res, err := p.Pull(context.Background(), asset, dest)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if hits != 0 {
		t.Errorf("dry run made %d request(s) to the server, want 0", hits)
	}
	if res.Skipped || res.Failed {
		t.Errorf("dry run reported skipped=%v failed=%v, want neither", res.Skipped, res.Failed)
	}
	if res.Reason != "would download" {
		t.Errorf("dry run reason = %q, want \"would download\"", res.Reason)
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Error("dry run wrote a file")
	}

	// Control: without DryRun the same call MUST contact the server, or the
	// zero-hits assertion above proves nothing.
	p.DryRun = false
	if _, err := p.Pull(context.Background(), asset, dest); err != nil {
		t.Fatalf("control run errored: %v", err)
	}
	if hits == 0 {
		t.Error("control: a real pull made no request, so the dry-run check is meaningless")
	}
}

func TestFileMD5AbsentIsNotAnError(t *testing.T) {
	got, err := FileMD5(filepath.Join(t.TempDir(), "nope.bin"))
	if err != nil {
		t.Fatalf("absent file produced an error: %v", err)
	}
	if got != "" {
		t.Errorf("absent file returned %q", got)
	}
}

// cutServer cuts its first cuts responses short, then serves the body.
func cutServer(t *testing.T, body []byte, cuts int64, gets *atomic.Int64) *httptest.Server {
	t.Helper()
	script := make([]string, cuts)
	for i := range script {
		script[i] = "cut"
	}
	return scriptedServer(t, body, script, gets)
}

// scriptedServer answers request n with script[n]: "503", or "cut" - the
// full Content-Length header, a few bytes, then a dropped connection.
// Past the end of the script it serves the whole body.
func scriptedServer(t *testing.T, body []byte, script []string, gets *atomic.Int64) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := int(gets.Add(1)) - 1
		step := "ok"
		if n < len(script) {
			step = script[n]
		}
		if step == "503" {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		if step == "ok" {
			if _, err := w.Write(body); err != nil {
				t.Errorf("writing body: %v", err)
			}
			return
		}
		w.WriteHeader(http.StatusOK)
		if _, err := w.Write(body[:3]); err != nil {
			t.Errorf("writing partial body: %v", err)
		}
		w.(http.Flusher).Flush()
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Errorf("hijack: %v", err)
			return
		}
		_ = conn.Close()
	}))
}

// A connection that drops after the response began is retried from byte
// zero, and the file that lands is whole.
func TestPullRetriesABodyCutOffMidway(t *testing.T) {
	body := []byte("a released artifact, long enough to cut")
	var gets atomic.Int64
	srv := cutServer(t, body, 2, &gets)
	defer srv.Close()

	p := newPuller(srv.URL)
	p.Client.Retry = retry.Policy{Attempts: 3, Schedule: []time.Duration{time.Millisecond}}
	dest := filepath.Join(t.TempDir(), "thing.jar")
	asset := &nexus.Asset{Path: "/x/thing.jar", DownloadURL: srv.URL,
		FileSize: int64(len(body)), Checksum: nexus.Checksum{MD5: md5of(body)}}

	res, err := p.Pull(context.Background(), asset, dest)
	if err != nil || res.Failed {
		t.Fatalf("err=%v failed=%v (%s)", err, res.Failed, res.Reason)
	}
	if n := gets.Load(); n != 3 {
		t.Errorf("%d GETs, want 3 (two cut, one whole)", n)
	}
	got, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(body) {
		t.Errorf("landed %q, want the whole body", got)
	}
}

// The retry is bounded by -Retry, and a cut that outlasts it fails with
// nothing left behind under either name.
func TestPullGivesUpOnABodyCutEveryTime(t *testing.T) {
	body := []byte("a released artifact, long enough to cut")
	var gets atomic.Int64
	srv := cutServer(t, body, 99, &gets)
	defer srv.Close()

	p := newPuller(srv.URL)
	p.Client.Retry = retry.Policy{Attempts: 2, Schedule: []time.Duration{time.Millisecond}}
	dest := filepath.Join(t.TempDir(), "thing.jar")
	asset := &nexus.Asset{Path: "/x/thing.jar", DownloadURL: srv.URL,
		FileSize: int64(len(body)), Checksum: nexus.Checksum{MD5: md5of(body)}}

	if _, err := p.Pull(context.Background(), asset, dest); err == nil {
		t.Fatal("a download cut off on every attempt reported success")
	}
	if n := gets.Load(); n != 2 {
		t.Errorf("%d GETs, want 2 (-Retry 2)", n)
	}
	for _, f := range []string{dest, dest + ".part"} {
		if _, err := os.Stat(f); !os.IsNotExist(err) {
			t.Errorf("%s left behind", filepath.Base(f))
		}
	}
}

// Request failures and body cuts draw on ONE budget: -Retry 3 is at most
// three requests whatever the mix. A cut first is the case that tells a
// shared budget from a nested one.
func TestPullRetryBudgetIsSharedAcrossFailureKinds(t *testing.T) {
	body := []byte("a released artifact, long enough to cut")
	cases := []struct {
		script  []string
		wantOK  bool
		wantGet int64
	}{
		{[]string{"503", "cut"}, true, 3},
		{[]string{"cut", "503"}, true, 3},
		{[]string{"503", "503", "cut", "503", "503"}, false, 3},
		{[]string{"cut", "503", "503", "503"}, false, 3},
	}
	for _, tc := range cases {
		var gets atomic.Int64
		srv := scriptedServer(t, body, tc.script, &gets)
		p := newPuller(srv.URL)
		p.Client.Retry = retry.Policy{Attempts: 3, Schedule: []time.Duration{time.Millisecond}}
		dest := filepath.Join(t.TempDir(), "thing.jar")
		asset := &nexus.Asset{Path: "/x/thing.jar", DownloadURL: srv.URL,
			FileSize: int64(len(body)), Checksum: nexus.Checksum{MD5: md5of(body)}}

		res, err := p.Pull(context.Background(), asset, dest)
		ok := err == nil && !res.Failed
		if ok != tc.wantOK {
			t.Errorf("%v: ok=%v want %v (err=%v)", tc.script, ok, tc.wantOK, err)
		}
		if n := gets.Load(); n != tc.wantGet {
			t.Errorf("%v: %d requests, want %d", tc.script, n, tc.wantGet)
		}
		srv.Close()
	}
}
