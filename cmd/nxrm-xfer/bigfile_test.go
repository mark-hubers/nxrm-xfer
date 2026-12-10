package main

import (
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// bigSize is the artifact size for the slow-transfer tests. 500 MB is what
// Mark asked for and it is a realistic build artifact here.
//
// Generated, never committed: a 500 MB fixture in git would be a repository
// nobody can clone.
const bigSize = 500 << 20

// slowNexus serves a large body at a throttled rate, so a transfer takes
// MINUTES of wall clock while never stopping. That is the exact shape the old
// five-minute client timeout could not tell from a dead socket.
type slowNexus struct {
	body      []byte
	sum       string
	md5sum    string
	perChunk  time.Duration
	chunkSize int
	stallAt   int // byte offset to stop sending entirely; 0 means never
}

func (s *slowNexus) handler(t *testing.T) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("/service/rest/v1/repositories", func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewEncoder(w).Encode([]map[string]string{
			{"name": "big", "format": "raw", "type": "hosted"},
		}); err != nil {
			t.Errorf("encode: %v", err)
		}
	})

	mux.HandleFunc("/service/rest/v1/search/assets", func(w http.ResponseWriter, r *http.Request) {
		out := map[string]any{"items": []map[string]any{{
			"path":        "/big/artifact.bin",
			"downloadUrl": "http://" + r.Host + "/repository/big/artifact.bin",
			"fileSize":    len(s.body),
			"checksum":    map[string]string{"sha256": s.sum, "md5": s.md5sum},
		}}}
		if err := json.NewEncoder(w).Encode(out); err != nil {
			t.Errorf("encode: %v", err)
		}
	})

	mux.HandleFunc("/repository/big/artifact.bin", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprint(len(s.body)))
		flusher, _ := w.(http.Flusher)
		for off := 0; off < len(s.body); off += s.chunkSize {
			if s.stallAt > 0 && off >= s.stallAt {
				// Stop sending, keep the connection open. A socket that goes
				// quiet without closing is the hang being tested for.
				<-r.Context().Done()
				return
			}
			end := off + s.chunkSize
			if end > len(s.body) {
				end = len(s.body)
			}
			if _, err := w.Write(s.body[off:end]); err != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
			time.Sleep(s.perChunk)
		}
	})

	return mux
}

func makeBig(t *testing.T) *slowNexus {
	t.Helper()
	b := make([]byte, bigSize)
	// Not zeros: a run of identical bytes compresses and would let a transport
	// optimisation make the test faster than the thing it is measuring.
	for i := range b {
		b[i] = byte(i * 7 % 251)
	}
	sh := sha256.Sum256(b)
	m5 := md5.Sum(b)
	return &slowNexus{
		body: b, sum: hex.EncodeToString(sh[:]), md5sum: hex.EncodeToString(m5[:]),
		chunkSize: 4 << 20, perChunk: 0,
	}
}

// A 500 MB PULL THAT TAKES LONGER THAN THE OLD TIMEOUT STILL SUCCEEDS.
//
// The old client carried Timeout: 5 * time.Minute on the WHOLE request. This
// download is throttled so it runs well past a short deadline while never
// pausing - the exact case that used to be killed, and the reason the deadline
// was replaced by a stall detector.
//
// Throttled to a few seconds rather than minutes so the suite stays usable;
// what is being proven is that ELAPSED TIME alone never fails a moving
// transfer, and seconds prove that as well as minutes once the deadline is
// gone.
func TestABigSlowPullSucceedsAndReportsProgress(t *testing.T) {
	if testing.Short() {
		t.Skip("500 MB transfer; skipped with -short")
	}
	big := makeBig(t)
	big.perChunk = 30 * time.Millisecond // ~125 chunks -> ~4s of steady movement

	srv := httptest.NewServer(big.handler(t))
	defer srv.Close()

	dir := t.TempDir()
	bin := buildBinary(t)

	start := time.Now()
	stdout, stderr, code := run(t, bin, nil,
		"pull", "-RepositoryName", "big",
		"-RepositoryPathOrFile", "big/artifact.bin",
		"-LocalTarget", dir,
		"-RepoServerUrl", srv.URL, "-Anonymous",
		"-ProgressEvery", "1s", "-StallTimeout", "20s")
	took := time.Since(start)

	if code != exitOK {
		t.Fatalf("exit %d after %s\n%s\n%s", code, took, stdout, stderr)
	}

	got := filepath.Join(dir, "artifact.bin")
	fi, err := os.Stat(got)
	if err != nil {
		t.Fatalf("no file landed: %v", err)
	}
	if fi.Size() != int64(bigSize) {
		t.Fatalf("landed %d bytes, want %d", fi.Size(), bigSize)
	}

	// The bytes must be RIGHT, not merely numerous. A progress counter that
	// corrupts the stream would pass a size check.
	f, err := os.Open(got)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		t.Fatal(err)
	}
	if sum := hex.EncodeToString(h.Sum(nil)); sum != big.sum {
		t.Fatalf("content differs after transfer:\n got %s\nwant %s", sum, big.sum)
	}

	// Progress goes to stderr so stdout stays parseable.
	if !strings.Contains(stderr, "pulling artifact.bin") {
		t.Errorf("no progress line on stderr for a %s transfer:\n%s", took, stderr)
	}
	if strings.Contains(stdout, "pulling artifact.bin") {
		t.Error("a progress line reached STDOUT, which scripts parse")
	}
	t.Logf("500 MB pull in %s, verified sha256", took.Round(time.Millisecond))
}

// A PULL THAT STOPS MID-STREAM FAILS, AND SAYS SO.
//
// The server sends 100 MB and then goes silent WITHOUT closing the socket -
// the hang a person sees as "it froze at 20%". It must end with a stall error
// rather than waiting forever, and it must not leave a partial file behind
// under the real name.
func TestABigPullThatStallsIsCaughtAndLeavesNoFile(t *testing.T) {
	if testing.Short() {
		t.Skip("500 MB transfer; skipped with -short")
	}
	big := makeBig(t)
	big.perChunk = 5 * time.Millisecond
	big.stallAt = 100 << 20 // silent after 100 MB

	srv := httptest.NewServer(big.handler(t))
	defer srv.Close()

	dir := t.TempDir()
	bin := buildBinary(t)

	start := time.Now()
	stdout, stderr, code := run(t, bin, nil,
		"pull", "-RepositoryName", "big",
		"-RepositoryPathOrFile", "big/artifact.bin",
		"-LocalTarget", dir,
		"-RepoServerUrl", srv.URL, "-Anonymous",
		"-ProgressEvery", "1s", "-StallTimeout", "3s", "-Retry", "1")
	took := time.Since(start)

	if code == exitOK {
		t.Fatalf("a transfer that stopped dead reported success after %s\n%s", took, stdout)
	}
	if took > 60*time.Second {
		t.Errorf("took %s to notice a stall with -StallTimeout 3s", took)
	}
	if !strings.Contains(stderr, "stalled") {
		t.Errorf("the failure never says it stalled, so nobody can act on it:\n%s", stderr)
	}

	// The .part convention means a failed download leaves nothing under the
	// real name for the next run to compare against and call current.
	if _, err := os.Stat(filepath.Join(dir, "artifact.bin")); err == nil {
		t.Error("a stalled download left a partial file under the REAL name")
	}
	t.Logf("stall detected after %s", took.Round(time.Millisecond))
}

// A 500 MB PUSH of a real file on disk, verified by what the server received.
func TestABigPushSendsEveryByte(t *testing.T) {
	if testing.Short() {
		t.Skip("500 MB transfer; skipped with -short")
	}
	big := makeBig(t)

	var gotLen int64
	var gotSum string
	mux := http.NewServeMux()
	mux.HandleFunc("/service/rest/v1/repositories", func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewEncoder(w).Encode([]map[string]string{
			{"name": "big", "format": "raw", "type": "hosted"},
		}); err != nil {
			t.Errorf("encode: %v", err)
		}
	})
	// push resolves the repository by NAME, not from the list. Missing this
	// route made the tool answer HTTP 404 - a fault in the fake, not the tool.
	mux.HandleFunc("/service/rest/v1/repositories/big", func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewEncoder(w).Encode(map[string]string{
			"name": "big", "format": "raw", "type": "hosted",
		}); err != nil {
			t.Errorf("encode: %v", err)
		}
	})
	mux.HandleFunc("/service/rest/v1/search/assets", func(w http.ResponseWriter, r *http.Request) {
		if _, err := w.Write([]byte(`{"items":[]}`)); err != nil {
			t.Errorf("write: %v", err)
		}
	})
	mux.HandleFunc("/service/rest/v1/components", func(w http.ResponseWriter, r *http.Request) {
		mr, err := r.MultipartReader()
		if err != nil {
			t.Errorf("multipart: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		h := sha256.New()
		for {
			part, err := mr.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Errorf("part: %v", err)
				return
			}
			if part.FormName() == "raw.asset1" {
				n, cerr := io.Copy(h, part)
				if cerr != nil {
					t.Errorf("copy: %v", cerr)
				}
				gotLen = n
				gotSum = hex.EncodeToString(h.Sum(nil))
			}
		}
		w.WriteHeader(http.StatusNoContent)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	dir := t.TempDir()
	src := filepath.Join(dir, "artifact.bin")
	if err := os.WriteFile(src, big.body, 0o644); err != nil {
		t.Fatal(err)
	}

	bin := buildBinary(t)
	start := time.Now()
	stdout, stderr, code := run(t, bin, nil,
		"push", "-RepositoryName", "big", "-RepositoryPath", "big",
		"-LocalSource", dir,
		"-RepoServerUrl", srv.URL, "-Anonymous",
		"-ProgressEvery", "1s", "-StallTimeout", "60s")
	took := time.Since(start)

	if code != exitOK {
		t.Fatalf("exit %d after %s\n%s\n%s", code, took, stdout, stderr)
	}
	if gotLen != int64(bigSize) {
		t.Fatalf("server received %d bytes, want %d", gotLen, bigSize)
	}
	if gotSum != big.sum {
		t.Fatalf("server received different bytes:\n got %s\nwant %s", gotSum, big.sum)
	}
	t.Logf("500 MB push in %s, server-side sha256 matched", took.Round(time.Millisecond))
}
