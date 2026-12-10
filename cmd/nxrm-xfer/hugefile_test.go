package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// THE CLAIM UNDER TEST: moving a 4 GB artifact must not need 4 GB of memory.
//
// It is written into push.go ("A 500MB artifact must not need 500MB of RAM")
// and it is the reason this tool streams instead of buffering. Build agents
// and engineers' laptops routinely have less free memory than the artifacts
// they move, so if the claim is wrong the tool is unusable exactly where it
// is most needed - and nothing in the suite checked it.
//
// These tests are OFF unless NXRM_HUGE_TEST is set. They write gigabytes and
// take minutes, which is wrong for a suite that runs on every push; the point
// is to have them runnable on demand and honest when they run.
//
//	NXRM_HUGE_TEST=1 go test -run TestHuge -timeout 40m -v .
//
// Nothing here holds an artifact in memory - not the tool, and deliberately
// not the test either. A fixture that allocated 4 GB would be the memory hog
// it is trying to measure.

func hugeSize(t *testing.T) int64 {
	t.Helper()
	if os.Getenv("NXRM_HUGE_TEST") == "" {
		t.Skip("set NXRM_HUGE_TEST=1 to run multi-gigabyte transfers")
	}
	gb := int64(4)
	if v := os.Getenv("NXRM_HUGE_GB"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			t.Fatalf("NXRM_HUGE_GB=%q is not a number", v)
		}
		gb = n
	}
	return gb << 30
}

// patternReader generates bytes on the fly instead of holding them.
//
// The pattern is cheap, deterministic and NOT a repeating constant: a run of
// identical bytes would let HTTP compression or a filesystem optimisation
// carry the test rather than the tool.
type patternReader struct {
	remaining int64
	off       int64
}

func (p *patternReader) Read(b []byte) (int, error) {
	if p.remaining <= 0 {
		return 0, io.EOF
	}
	n := int64(len(b))
	if n > p.remaining {
		n = p.remaining
	}
	for i := int64(0); i < n; i++ {
		b[i] = byte((p.off + i) * 7 % 251)
	}
	p.off += n
	p.remaining -= n
	return int(n), nil
}

// sumOfPattern is the sha256 of size bytes of the pattern, computed by
// streaming it - so knowing the expected digest also costs no memory.
func sumOfPattern(size int64) string {
	h := sha256.New()
	if _, err := io.Copy(h, &patternReader{remaining: size}); err != nil {
		panic(err) // an in-memory hash cannot fail; a panic here is a bug
	}
	return hex.EncodeToString(h.Sum(nil))
}

// hugeServer streams a generated artifact and hashes whatever is uploaded,
// holding neither.
type hugeServer struct {
	size int64
	sum  string

	mu       sync.Mutex
	gotLen   int64
	gotHash  hash.Hash
	gotCount int
}

func newHugeServer(size int64) *hugeServer {
	return &hugeServer{size: size, sum: sumOfPattern(size), gotHash: sha256.New()}
}

func (s *hugeServer) handler(t *testing.T) http.Handler {
	mux := http.NewServeMux()
	repo := map[string]string{"name": "huge", "format": "raw", "type": "hosted"}

	mux.HandleFunc("/service/rest/v1/repositories/huge", func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewEncoder(w).Encode(repo); err != nil {
			t.Errorf("encode: %v", err)
		}
	})
	mux.HandleFunc("/service/rest/v1/repositories", func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewEncoder(w).Encode([]map[string]string{repo}); err != nil {
			t.Errorf("encode: %v", err)
		}
	})

	mux.HandleFunc("/service/rest/v1/search/assets", func(w http.ResponseWriter, r *http.Request) {
		if s.size == 0 {
			if _, err := w.Write([]byte(`{"items":[]}`)); err != nil {
				t.Errorf("write: %v", err)
			}
			return
		}
		out := map[string]any{"items": []map[string]any{{
			"path":        "/huge/artifact.bin",
			"downloadUrl": "http://" + r.Host + "/repository/huge/artifact.bin",
			"fileSize":    s.size,
			"checksum":    map[string]string{"sha256": s.sum},
		}}}
		if err := json.NewEncoder(w).Encode(out); err != nil {
			t.Errorf("encode: %v", err)
		}
	})

	mux.HandleFunc("/repository/huge/artifact.bin", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprint(s.size))
		// Streamed from the generator: the server never holds the artifact
		// either, so a memory figure measured here is the TOOL's.
		if _, err := io.Copy(w, &patternReader{remaining: s.size}); err != nil {
			return // client went away; not a test failure
		}
	})

	mux.HandleFunc("/service/rest/v1/components", func(w http.ResponseWriter, r *http.Request) {
		mr, err := r.MultipartReader()
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		for {
			part, perr := mr.NextPart()
			if perr == io.EOF {
				break
			}
			if perr != nil {
				return
			}
			if strings.HasSuffix(part.FormName(), "asset1") {
				s.mu.Lock()
				n, cerr := io.Copy(s.gotHash, part)
				s.gotLen += n
				s.gotCount++
				s.mu.Unlock()
				if cerr != nil {
					return
				}
			}
		}
		w.WriteHeader(http.StatusNoContent)
	})

	return mux
}

// A MULTI-GIGABYTE PULL COSTS TENS OF MEGABYTES, NOT GIGABYTES.
func TestHugePullStreamsWithoutBufferingIt(t *testing.T) {
	size := hugeSize(t)
	srv := httptest.NewServer(newHugeServer(size).handler(t))
	defer srv.Close()

	dir := t.TempDir()
	bin := buildBinary(t)

	cmd := exec.Command(bin, "pull", "-RepositoryName", "huge",
		"-RepositoryPathOrFile", "huge/artifact.bin", "-LocalTarget", dir,
		"-RepoServerUrl", srv.URL, "-Anonymous",
		"-ProgressEvery", "10s", "-StallTimeout", "120s")
	cmd.Stdout, cmd.Stderr = io.Discard, os.Stderr

	start := time.Now()
	if err := cmd.Run(); err != nil {
		t.Fatalf("pull of %d GB failed: %v", size>>30, err)
	}
	took := time.Since(start)

	fi, err := os.Stat(filepath.Join(dir, "artifact.bin"))
	if err != nil {
		t.Fatalf("nothing landed: %v", err)
	}
	if fi.Size() != size {
		t.Fatalf("landed %d bytes, want %d", fi.Size(), size)
	}

	rss := peakRSS(cmd.ProcessState)
	t.Logf("%d GB pull in %s, peak RSS %d MB", size>>30, took.Round(time.Second), rss>>20)

	// The tool must stay far below the artifact. A tenth of it is already a
	// generous ceiling for something that streams; buffering would land at or
	// above the full size.
	if rss > 0 && rss > size/10 {
		t.Errorf("peak RSS %d MB for a %d GB transfer - it is buffering, and a "+
			"build agent with less memory than the artifact would be killed",
			rss>>20, size>>30)
	}
}

// The same for a push, from a real file on disk.
func TestHugePushStreamsWithoutBufferingIt(t *testing.T) {
	size := hugeSize(t)
	hs := newHugeServer(0) // nothing there yet, so the push is not skipped
	srv := httptest.NewServer(hs.handler(t))
	defer srv.Close()

	dir := t.TempDir()
	src := filepath.Join(dir, "artifact.bin")
	f, err := os.Create(src)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(f, &patternReader{remaining: size}); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	bin := buildBinary(t)
	cmd := exec.Command(bin, "push", "-RepositoryName", "huge",
		"-RepositoryPath", "huge", "-LocalSource", dir,
		"-RepoServerUrl", srv.URL, "-Anonymous",
		"-ProgressEvery", "10s", "-StallTimeout", "120s")
	cmd.Stdout, cmd.Stderr = io.Discard, os.Stderr

	start := time.Now()
	if err := cmd.Run(); err != nil {
		t.Fatalf("push of %d GB failed: %v", size>>30, err)
	}
	took := time.Since(start)

	hs.mu.Lock()
	gotLen, gotSum := hs.gotLen, hex.EncodeToString(hs.gotHash.Sum(nil))
	hs.mu.Unlock()

	if gotLen != size {
		t.Fatalf("server received %d bytes, want %d", gotLen, size)
	}
	if want := sumOfPattern(size); gotSum != want {
		t.Fatalf("server received different bytes:\n got %s\nwant %s", gotSum, want)
	}

	rss := peakRSS(cmd.ProcessState)
	t.Logf("%d GB push in %s, peak RSS %d MB", size>>30, took.Round(time.Second), rss>>20)
	if rss > 0 && rss > size/10 {
		t.Errorf("peak RSS %d MB for a %d GB upload - it is buffering", rss>>20, size>>30)
	}
}

// SEVERAL LARGE TRANSFERS AT ONCE, which is what -Concurrency does in a real
// build. Memory must scale with the number of workers, not with the total
// bytes: three 2 GB pulls at once is 6 GB moved and must not be 6 GB held.
func TestHugeConcurrentPullsStayBounded(t *testing.T) {
	size := hugeSize(t) / 2 // per file, so three of them is 1.5x the setting
	srv := httptest.NewServer(newHugeServer(size).handler(t))
	defer srv.Close()

	bin := buildBinary(t)
	const workers = 3

	var wg sync.WaitGroup
	peaks := make([]int64, workers)
	errs := make([]error, workers)
	start := time.Now()

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			dir := t.TempDir()
			cmd := exec.Command(bin, "pull", "-RepositoryName", "huge",
				"-RepositoryPathOrFile", "huge/artifact.bin", "-LocalTarget", dir,
				"-RepoServerUrl", srv.URL, "-Anonymous",
				"-ProgressEvery", "10s", "-StallTimeout", "180s")
			cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
			if err := cmd.Run(); err != nil {
				errs[i] = err
				return
			}
			peaks[i] = peakRSS(cmd.ProcessState)
			fi, err := os.Stat(filepath.Join(dir, "artifact.bin"))
			if err != nil {
				errs[i] = err
				return
			}
			if fi.Size() != size {
				errs[i] = fmt.Errorf("worker %d landed %d bytes, want %d", i, fi.Size(), size)
			}
		}(i)
	}
	wg.Wait()
	took := time.Since(start)

	for i, err := range errs {
		if err != nil {
			t.Fatalf("worker %d: %v", i, err)
		}
	}
	var total int64
	for i, p := range peaks {
		t.Logf("worker %d peak RSS %d MB", i, p>>20)
		total += p
	}
	// MB, not GB. The per-worker size is the total split between workers, so
	// an integer GB truncated it: a 1 GB budget across three workers printed
	// "3 concurrent 0 GB pulls", which reads as a test that moved nothing and
	// measured nothing. The whole value of this test is the number it reports,
	// and a unit too coarse to show the quantity destroys it.
	t.Logf("%d concurrent %d MB pulls in %s, combined peak RSS %d MB",
		workers, size>>20, took.Round(time.Second), total>>20)

	if total > 0 && total > size {
		t.Errorf("combined peak RSS %d MB exceeds ONE artifact (%d MB) - "+
			"concurrency is multiplying held bytes rather than streams",
			total>>20, size>>20)
	}
}
