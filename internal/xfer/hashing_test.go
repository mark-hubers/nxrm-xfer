package xfer

// The sha256 preference, pinned from every side it can matter.
//
// The server decides which checksums an asset carries. When it offers
// sha256, that is the one that decides - md5 collisions can be
// manufactured, sha256's cannot - and when it offers only md5, the tool
// still works exactly as it always did. Every test here holds one edge of
// that contract.

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mark-hubers/nxrm-xfer/internal/nexus"
)

func sha256hex(s string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(s)))
}

func TestBestPrefersSHA256(t *testing.T) {
	for _, c := range []struct {
		in         nexus.Checksum
		algo, want string
	}{
		{nexus.Checksum{MD5: "m", SHA256: "s"}, "sha256", "s"},
		{nexus.Checksum{SHA256: "s"}, "sha256", "s"},
		{nexus.Checksum{MD5: "m"}, "md5", "m"},
		// sha1 became a real tier when maven2 direct access arrived: a
		// coordinate-less maven2 asset's ONLY server checksum is the
		// content ETag, which is its sha1. It sits below sha256 and above
		// md5. SHA512 stays ignored - nothing local computes it.
		{nexus.Checksum{SHA1: "s1", SHA512: "ignored"}, "sha1", "s1"},
		{nexus.Checksum{SHA1: "s1", MD5: "m"}, "sha1", "s1"},
		{nexus.Checksum{SHA512: "ignored"}, "", ""},
	} {
		algo, want := c.in.Best()
		if algo != c.algo || want != c.want {
			t.Errorf("Best(%+v) = %q %q, want %q %q", c.in, algo, want, c.algo, c.want)
		}
	}
}

func TestDigestFileComputesBothAndTreatsAbsenceAsEmpty(t *testing.T) {
	p := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(p, []byte("payload"), 0o644); err != nil {
		t.Fatal(err)
	}
	d, err := digestFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if d.MD5 != md5of([]byte("payload")) {
		t.Errorf("md5 = %q", d.MD5)
	}
	if d.SHA256 != sha256hex("payload") {
		t.Errorf("sha256 = %q", d.SHA256)
	}
	// Absent is an ordinary answer, not an error - "not there yet" is a
	// normal pull state.
	if d, err := digestFile(filepath.Join(t.TempDir(), "missing")); err != nil || d.MD5 != "" || d.SHA256 != "" {
		t.Errorf("absent file: digest=%+v err=%v, want empty and nil", d, err)
	}
}

// pullServer serves one downloadable body; the caller decides what checksums
// the asset ADVERTISES, which is the whole variable under test here.
func pullServer(t *testing.T, body string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := w.Write([]byte(body)); err != nil {
			t.Errorf("writing: %v", err)
		}
	}))
}

func TestPullSkipsOnSHA256OnlyAsset(t *testing.T) {
	// A raw asset that publishes sha256 and NO md5. Before the preference
	// layer this could never skip - the md5 compare had nothing to compare.
	dir := t.TempDir()
	local := filepath.Join(dir, "thing.bin")
	if err := os.WriteFile(local, []byte("payload"), 0o644); err != nil {
		t.Fatal(err)
	}

	p := &Puller{Client: nexus.New("http://unused.invalid", "", "")}
	res, err := p.Pull(context.Background(), &nexus.Asset{
		Path:     "/a/thing.bin",
		Checksum: nexus.Checksum{SHA256: sha256hex("payload")},
	}, local)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Skipped {
		t.Fatalf("identical sha256-only asset was not skipped: %+v", res)
	}
	if res.HashAlgo != "sha256" {
		t.Errorf("HashAlgo = %q, want sha256", res.HashAlgo)
	}
}

func TestPullPrefersSHA256OverAWrongMD5(t *testing.T) {
	// The server offers BOTH, and they disagree about the same bytes: the
	// md5 is garbage, the sha256 is right. Preferring the strong one is a
	// deliberate decision this test pins - if the compare ever quietly
	// reverts to md5-first, a correct download starts failing verification.
	srv := pullServer(t, "payload")
	defer srv.Close()

	dir := t.TempDir()
	p := &Puller{Client: nexus.New(srv.URL, "", "")}
	res, err := p.Pull(context.Background(), &nexus.Asset{
		Path:        "/a/thing.bin",
		DownloadURL: srv.URL + "/dl/thing.bin",
		Checksum: nexus.Checksum{
			MD5:    "00000000000000000000000000000000",
			SHA256: sha256hex("payload"),
		},
	}, filepath.Join(dir, "thing.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if !res.Downloaded {
		t.Fatalf("a download with a correct sha256 did not verify: %+v", res)
	}
}

func TestPullFailsOnWrongSHA256AndKeepsNothing(t *testing.T) {
	srv := pullServer(t, "what actually arrived")
	defer srv.Close()

	dir := t.TempDir()
	local := filepath.Join(dir, "thing.bin")
	p := &Puller{Client: nexus.New(srv.URL, "", "")}
	res, err := p.Pull(context.Background(), &nexus.Asset{
		Path:        "/a/thing.bin",
		DownloadURL: srv.URL + "/dl/thing.bin",
		Checksum:    nexus.Checksum{SHA256: sha256hex("what the server claimed")},
	}, local)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Failed {
		t.Fatalf("a wrong sha256 was accepted: %+v", res)
	}
	if !strings.Contains(res.Reason, "sha256") {
		t.Errorf("the reason does not name the algorithm: %q", res.Reason)
	}
	if _, err := os.Stat(local); err == nil {
		t.Error("the mismatched file was left on disk")
	}
	if _, err := os.Stat(local + ".part"); err == nil {
		t.Error("the .part file was left behind")
	}
}

func TestPushSkipsOnSHA256OnlyExisting(t *testing.T) {
	content := "already uploaded"
	existing := []nexus.Asset{{
		Path:     "/area/sub/thing.txt",
		Checksum: nexus.Checksum{SHA256: sha256hex(content)},
	}}
	cap := &capture{}
	srv := pushServer(t, cap, existing, http.StatusNoContent)
	defer srv.Close()

	root := t.TempDir()
	file := writeTemp(t, root, "sub/thing.txt", content)

	p := &Pusher{Client: nexus.New(srv.URL, "", ""), Repository: "r", RepoPath: "area", Format: "raw"}
	res, err := p.Push(context.Background(), root, file)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Skipped {
		t.Fatalf("identical sha256-only asset was not skipped: %s", res.Reason)
	}
	if res.HashAlgo != "sha256" {
		t.Errorf("HashAlgo = %q, want sha256", res.HashAlgo)
	}
	if cap.posts != 0 {
		t.Errorf("a skipped file still produced %d POST(s)", cap.posts)
	}
}

func TestUploadVerifiesAgainstSHA256OnlyStore(t *testing.T) {
	// The read-back confirmation when the server publishes only sha256 for
	// the stored asset. Before the preference layer this reported
	// "no checksum offered to confirm it" for such stores.
	defer shortenVerify(t)()

	content := "payload"
	mux := http.NewServeMux()
	mux.HandleFunc("/service/rest/v1/repositories/", func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewEncoder(w).Encode(map[string]string{
			"name": "r", "format": "raw", "type": "hosted"}); err != nil {
			t.Errorf("encode: %v", err)
		}
	})
	uploaded := false
	mux.HandleFunc("/service/rest/v1/components", func(w http.ResponseWriter, r *http.Request) {
		uploaded = true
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
		if uploaded && r.URL.Query().Get("name") == "/area/thing.txt" {
			out.Items = append(out.Items, asset{
				Path:     "/area/thing.txt",
				Checksum: map[string]string{"sha256": sha256hex(content)},
			})
		}
		if err := json.NewEncoder(w).Encode(out); err != nil {
			t.Errorf("encode: %v", err)
		}
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	root := t.TempDir()
	file := writeTemp(t, root, "thing.txt", content)

	p := &Pusher{Client: nexus.New(srv.URL, "", ""), Repository: "r", RepoPath: "area", Format: "raw"}
	res, err := p.Push(context.Background(), root, file)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Uploaded || res.Failed {
		t.Fatalf("sha256-only confirmation failed: uploaded=%v failed=%v reason=%q",
			res.Uploaded, res.Failed, res.Reason)
	}
	if strings.Contains(res.Reason, "no checksum offered") {
		t.Errorf("sha256 was not accepted as confirmation: %q", res.Reason)
	}
	if res.HashAlgo != "sha256" {
		t.Errorf("HashAlgo = %q, want sha256", res.HashAlgo)
	}
}
