package xfer

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mark-hubers/nxrm-xfer/internal/nexus"
)

// Post-upload verification.
//
// Without it, exit 4 - "bytes moved but the checksum did not match afterwards" -
// was documented and unreachable for a push: nothing ever set Failed. Nexus
// computes the checksum server-side on ingest, so reading it back is one cheap
// GET against a value derived independently of anything sent.
//
// verifyingServer serves back whatever checksum it is told to, so a disagreement
// can be staged.
func verifyingServer(t *testing.T, storedMD5 string, present bool) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	var mu sync.Mutex
	uploaded := false

	mux.HandleFunc("/service/rest/v1/repositories/", func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewEncoder(w).Encode(map[string]string{
			"name": "r", "format": "raw", "type": "hosted"}); err != nil {
			t.Errorf("encode: %v", err)
		}
	})
	mux.HandleFunc("/service/rest/v1/components", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		uploaded = true
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	// STATEFUL, like the real thing: nothing is there before the upload, and
	// the asset appears afterwards. Serving it on the first lookup would make
	// push skip, and the test would prove nothing about verification.
	//
	// It serves ONE FIXED PATH, and answers with nothing for anything else.
	//
	// It used to answer with the name it was asked for. The client's matchPath
	// then compared that answer against what it had requested, so the two
	// agreed by construction: verify the wrong asset path and the fixture
	// handed the wrong path straight back, matchPath matched it, and the test
	// passed. The fixture could not distinguish a correct verify from a wrong
	// one, which is the only thing it exists to check.
	mux.HandleFunc("/service/rest/v1/search/assets", func(w http.ResponseWriter, r *http.Request) {
		type asset struct {
			Path     string            `json:"path"`
			Checksum map[string]string `json:"checksum"`
		}
		out := struct {
			Items []asset `json:"items"`
		}{}

		q := r.URL.Query()
		mu.Lock()
		show := present && uploaded
		mu.Unlock()

		// Exact lookup, or the fuzzy leaf fallback FindAsset drops to when the
		// exact name misses. Both must name THIS asset to be answered.
		wanted := q.Get("name") == servedPath ||
			q.Get("q") == servedPath[strings.LastIndex(servedPath, "/")+1:]

		if show && wanted {
			out.Items = append(out.Items, asset{
				Path: servedPath, Checksum: map[string]string{"md5": storedMD5}})
		}
		if err := json.NewEncoder(w).Encode(out); err != nil {
			t.Errorf("encode: %v", err)
		}
	})
	return httptest.NewServer(mux)
}

// The asset every verification fixture serves, matching a push of thing.txt
// into -RepositoryPath area. Hardcoded on purpose: an expectation the server
// did not get from the request is what lets a wrong verify path show up.
// The leading slash is NormaliseAssetPath's doing, and it is part of
// what this asserts: verification has to ask for the normalised path.
const servedPath = "/area/thing.txt"

// md5 of "payload", which is what the helper writes.
const payloadMD5 = "321c3cf486ed509164edec1e1981fec8"

func TestUploadIsVerifiedAgainstWhatTheServerStored(t *testing.T) {
	defer shortenVerify(t)()

	srv := verifyingServer(t, payloadMD5, true)
	defer srv.Close()

	root := t.TempDir()
	file := writeTemp(t, root, "thing.txt", "payload")
	p := &Pusher{Client: nexus.New(srv.URL, "", ""), Repository: "r",
		RepoPath: "area", Format: "raw"}

	res, err := p.Push(context.Background(), root, file)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Uploaded || res.Failed {
		t.Errorf("a matching checksum was not accepted: uploaded=%v failed=%v reason=%q",
			res.Uploaded, res.Failed, res.Reason)
	}
	// The server's value is carried out, so the table can show both.
	if res.RemoteHash != payloadMD5 {
		t.Errorf("RemoteHash = %q, want the stored one", res.RemoteHash)
	}
}

// The case the whole feature exists for.
func TestUploadFailsWhenTheServerStoredSomethingElse(t *testing.T) {
	defer shortenVerify(t)()

	srv := verifyingServer(t, "00000000000000000000000000000000", true)
	defer srv.Close()

	root := t.TempDir()
	file := writeTemp(t, root, "thing.txt", "payload")
	p := &Pusher{Client: nexus.New(srv.URL, "", ""), Repository: "r",
		RepoPath: "area", Format: "raw"}

	res, err := p.Push(context.Background(), root, file)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Failed {
		t.Fatal("a mismatched checksum was reported as a successful upload")
	}
	if res.Uploaded {
		t.Error("Uploaded is still true on a failed verification")
	}
	// The reason must carry BOTH values, or nobody can tell what happened.
	for _, want := range []string{payloadMD5, "00000000"} {
		if !strings.Contains(res.Reason, want) {
			t.Errorf("reason does not include %q: %q", want, res.Reason)
		}
	}
}

// An asset that never becomes searchable is UNCONFIRMED, not failed.
//
// This test used to assert the opposite. The server answered 204, so the upload
// itself is not in doubt - only the confirmation is, and Nexus indexes the
// search API asynchronously after ingest. Calling a good push corrupt is the
// more expensive mistake: a pipeline branching on exit 4 starts a data-recovery
// nobody needs, for a server that was merely busy.
func TestUnsearchableAssetIsUnconfirmedNotFailed(t *testing.T) {
	defer shortenVerify(t)()

	srv := verifyingServer(t, "", false)
	defer srv.Close()

	root := t.TempDir()
	file := writeTemp(t, root, "thing.txt", "payload")
	p := &Pusher{Client: nexus.New(srv.URL, "", ""), Repository: "r",
		RepoPath: "area", Format: "raw"}

	res, err := p.Push(context.Background(), root, file)
	if err != nil {
		t.Fatal(err)
	}
	if res.Failed {
		t.Errorf("an unindexed asset was called a failure: %q", res.Reason)
	}
	if !res.Uploaded {
		t.Error("the upload itself was discarded")
	}
	// It must SAY it is unconfirmed, or the reader assumes it was verified.
	if !strings.Contains(res.Reason, "index") {
		t.Errorf("the reason does not mention the index: %q", res.Reason)
	}
}

// THE CASE THAT MATTERS MOST: overwriting a file while the index is stale.
//
// Re-pushing a changed artifact is this tool's core workflow. If the search
// index still holds the PREVIOUS entry, a naive verify reads the old checksum,
// calls it a mismatch, and reports data corruption on a perfectly good push -
// revoking Uploaded so the table denies it even happened.
//
// The previous checksum is the signature of lag. Any OTHER value is a real
// disagreement about bytes the server accepted.
func TestStaleIndexOnOverwriteIsNotReportedAsCorruption(t *testing.T) {
	defer shortenVerify(t)()

	// The server keeps answering with the OLD content's checksum.
	const oldMD5 = "5f4dcc3b5aa765d61d8327deb882cf99"
	srv := verifyingServerAlwaysStale(t, oldMD5)
	defer srv.Close()

	root := t.TempDir()
	file := writeTemp(t, root, "thing.txt", "payload")
	p := &Pusher{Client: nexus.New(srv.URL, "", ""), Repository: "r",
		RepoPath: "area", Format: "raw"}

	res, err := p.Push(context.Background(), root, file)
	if err != nil {
		t.Fatal(err)
	}
	if res.Failed {
		t.Errorf("a stale index was reported as corruption: %q", res.Reason)
	}
	if !strings.Contains(res.Reason, "previous version") {
		t.Errorf("the reason does not identify it as lag: %q", res.Reason)
	}
}

// And a genuinely different checksum is still a failure, or the leniency above
// would swallow the thing verification exists to catch.
func TestAnUnrelatedChecksumIsStillAFailure(t *testing.T) {
	defer shortenVerify(t)()

	srv := verifyingServer(t, "00000000000000000000000000000000", true)
	defer srv.Close()

	root := t.TempDir()
	file := writeTemp(t, root, "thing.txt", "payload")
	p := &Pusher{Client: nexus.New(srv.URL, "", ""), Repository: "r",
		RepoPath: "area", Format: "raw"}

	res, err := p.Push(context.Background(), root, file)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Failed {
		t.Error("an unrelated checksum was accepted")
	}
}

// shortenVerify makes the index-lag wait negligible for tests, and restores it.
func shortenVerify(t *testing.T) func() {
	t.Helper()
	attempts, gap := verifyAttempts, verifyGap
	verifyAttempts, verifyGap = 2, time.Millisecond
	return func() { verifyAttempts, verifyGap = attempts, gap }
}

// verifyingServerAlwaysStale answers every lookup with the same checksum, both
// before and after the upload - which is what a lagging index looks like on an
// overwrite.
func verifyingServerAlwaysStale(t *testing.T, storedMD5 string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/service/rest/v1/repositories/", func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewEncoder(w).Encode(map[string]string{
			"name": "r", "format": "raw", "type": "hosted"}); err != nil {
			t.Errorf("encode: %v", err)
		}
	})
	mux.HandleFunc("/service/rest/v1/components", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/service/rest/v1/search/assets", func(w http.ResponseWriter, r *http.Request) {
		type asset struct {
			Path     string            `json:"path"`
			Checksum map[string]string `json:"checksum"`
		}
		// The fixed path, not the query - see verifyingServer for why echoing
		// the request back makes the fixture agree with itself.
		out := struct {
			Items []asset `json:"items"`
		}{}
		q := r.URL.Query()
		if q.Get("name") == servedPath ||
			q.Get("q") == servedPath[strings.LastIndex(servedPath, "/")+1:] {
			out.Items = append(out.Items, asset{
				Path:     servedPath,
				Checksum: map[string]string{"md5": storedMD5},
			})
		}
		if err := json.NewEncoder(w).Encode(out); err != nil {
			t.Errorf("encode: %v", err)
		}
	})
	return httptest.NewServer(mux)
}

// A verification that cannot be PERFORMED is not a failure. The upload
// succeeded and only the confirmation is missing, so it is reported as
// unconfirmed rather than turning a good push into a bad one.
func TestUploadIsNotFailedWhenNoChecksumIsOffered(t *testing.T) {
	defer shortenVerify(t)()

	srv := verifyingServer(t, "", true) // present, but no md5
	defer srv.Close()

	root := t.TempDir()
	file := writeTemp(t, root, "thing.txt", "payload")
	p := &Pusher{Client: nexus.New(srv.URL, "", ""), Repository: "r",
		RepoPath: "area", Format: "raw"}

	res, err := p.Push(context.Background(), root, file)
	if err != nil {
		t.Fatal(err)
	}
	if res.Failed {
		t.Errorf("an unconfirmable upload was marked failed: %q", res.Reason)
	}
	if !res.Uploaded {
		t.Error("the upload itself was discarded")
	}
	if !strings.Contains(res.Reason, "no checksum") {
		t.Errorf("the reason does not say why it is unconfirmed: %q", res.Reason)
	}
}

// -DisableMd5Check already means "do not spend time comparing checksums", so it
// A server that answers 204 WITHOUT READING THE BODY, with checksums
// disabled, used to produce Uploaded:true and total silence - zero bytes
// stored, nothing said. Found by a release-readiness review that built
// exactly that server. The existence read-back now runs even under
// -DisableChecksum, so the push still reports Uploaded (the server did
// accept it; failing a good push starts a recovery nobody needs) but SAYS
// the confirmation is missing instead of saying nothing.
func TestASwallowedUploadUnderNoChecksumIsSaidOutLoud(t *testing.T) {
	oldAttempts, oldGap := verifyAttempts, verifyGap
	verifyAttempts, verifyGap = 1, 0
	t.Cleanup(func() { verifyAttempts, verifyGap = oldAttempts, oldGap })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/search/") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"items":[]}`)
			return
		}
		// The bug's shape: accept the upload without touching r.Body.
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	root := t.TempDir()
	file := writeTemp(t, root, "thing.txt", "twenty bytes of data")
	p := &Pusher{Client: nexus.New(srv.URL, "", ""), Repository: "r",
		RepoPath: "area", Format: "raw", NoChecksum: true}

	res, err := p.Push(context.Background(), root, file)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Uploaded {
		t.Error("the server accepted the upload; Uploaded should say so")
	}
	if res.Reason == "" || !strings.Contains(res.Reason, "not searchable") {
		t.Errorf("a push the server never stored must SAY it is unconfirmed, got %q", res.Reason)
	}
}

// turns this off too rather than introducing a second flag.
func TestDisableMd5CheckSkipsVerification(t *testing.T) {
	srv := verifyingServer(t, "deliberately-wrong", true)
	defer srv.Close()

	root := t.TempDir()
	file := writeTemp(t, root, "thing.txt", "payload")
	p := &Pusher{Client: nexus.New(srv.URL, "", ""), Repository: "r",
		RepoPath: "area", Format: "raw", NoChecksum: true}

	res, err := p.Push(context.Background(), root, file)
	if err != nil {
		t.Fatal(err)
	}
	if res.Failed {
		t.Errorf("verification ran despite -DisableMd5Check: %q", res.Reason)
	}
	if !res.Uploaded {
		t.Error("the upload did not happen")
	}
}
