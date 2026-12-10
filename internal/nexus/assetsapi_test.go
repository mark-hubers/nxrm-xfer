package nexus

// THE FAILURE THESE PIN WAS MEASURED, NOT IMAGINED.
//
// 2026-08-26, the public NXRM: a yum PROXY repository whose asset SEARCH index
// returned nothing on every query while its plain assets API listed 94 files
// the repository was serving. Reproduced from this Mac with both slash forms,
// and the empty pages carried continuation tokens which were followed to the
// end, so the pager was not the cause.
//
// Every server below is that state: search says nothing, assets says the truth.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// staleIndexServer answers search queries with an empty result and the assets
// API with the real contents, which is exactly what was measured.
//
// searchHits counts search requests so a test can prove the fallback did not
// replace the fast path, only follow it.
func staleIndexServer(t *testing.T, assets []Asset) (*httptest.Server, *atomic.Int64, *atomic.Int64) {
	t.Helper()
	var searchHits, assetHits atomic.Int64

	return httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			body := assetSearchResult{}

			switch {
			case strings.Contains(r.URL.Path, "/search/assets"):
				searchHits.Add(1)
				// The index is empty. Note it still answers 200: a stale index
				// is not an error, which is what makes this undetectable from
				// a status code.
			case strings.HasSuffix(r.URL.Path, "/assets"):
				assetHits.Add(1)
				body.Items = assets
			default:
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(body)
		})), &searchHits, &assetHits
}

func clientFor(url string) *Client {
	return &Client{BaseURL: url, HTTP: http.DefaultClient}
}

// find MUST NOT SAY "NOT THERE, WITH AUTHORITY" ABOUT A FILE THE REPOSITORY
// WILL SERVE. Before the fallback this returned nil, which find reports as
// exit 6 - the one exit code that means the tool asked and got a definite no.
func TestFindAssetFallsBackWhenTheIndexIsEmpty(t *testing.T) {
	want := "/pkgs/thing-1.0.rpm"
	srv, searchHits, assetHits := staleIndexServer(t, []Asset{
		{Path: "/pkgs/other.rpm", DownloadURL: "http://x/other"},
		{Path: want, DownloadURL: "http://x/thing", FileSize: 42,
			Checksum: Checksum{SHA256: "abc"}},
	})
	defer srv.Close()

	got, err := clientFor(srv.URL).FindAsset(context.Background(), "yum-proxy", want)
	if err != nil {
		t.Fatalf("the fallback returned an error: %v", err)
	}
	if got == nil {
		t.Fatal("a file the repository serves was reported as absent - " +
			"find would answer exit 6, \"not there, with authority\"")
	}
	if got.Path != want {
		t.Errorf("matched the wrong asset: %q", got.Path)
	}
	// The checksum has to survive the fallback, or the file can be found and
	// then neither skipped nor verified - which would trade one silent failure
	// for another.
	if got.Checksum.SHA256 != "abc" {
		t.Errorf("the checksum was lost on the fallback path: %+v", got.Checksum)
	}
	if searchHits.Load() == 0 {
		t.Error("search was never tried, so the fallback has replaced the fast path")
	}
	if assetHits.Load() == 0 {
		t.Error("the assets API was never reached")
	}
}

// A pull that lists nothing does no work and reports success. That is correct
// for an empty subtree and wrong for an unreadable index, and the two are
// indistinguishable from the search response alone.
func TestListAssetsUnderFallsBackWhenTheIndexIsEmpty(t *testing.T) {
	srv, _, assetHits := staleIndexServer(t, []Asset{
		{Path: "/area/a.txt"},
		{Path: "/area/deep/b.txt"},
		{Path: "/areaother/c.txt"}, // must NOT match: no trailing-slash boundary
		{Path: "/elsewhere/d.txt"},
	})
	defer srv.Close()

	got, err := clientFor(srv.URL).ListAssetsUnder(context.Background(), "yum-proxy", "/area")
	if err != nil {
		t.Fatalf("the fallback returned an error: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d asset(s), want 2: %+v", len(got), got)
	}
	// The prefix rule must be IDENTICAL to the search-based walk. Two matchers
	// that disagree would be worse than one that is occasionally slow.
	for _, a := range got {
		if !strings.HasPrefix(a.Path, "/area/") {
			t.Errorf("the fallback matched outside the subtree: %q", a.Path)
		}
	}
	if assetHits.Load() == 0 {
		t.Error("the assets API was never reached")
	}
}

// THE FALLBACK MUST NOT RUN WHEN THE INDEX WORKS. It walks every asset in the
// repository, so paying for it on a healthy lookup would make every transfer
// slower to fix a failure that is rare.
func TestTheFallbackDoesNotRunWhenSearchAnswers(t *testing.T) {
	want := "/pkgs/thing-1.0.rpm"
	var assetHits atomic.Int64

	srv := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if strings.HasSuffix(r.URL.Path, "/assets") &&
				!strings.Contains(r.URL.Path, "/search/") {
				assetHits.Add(1)
			}
			_ = json.NewEncoder(w).Encode(assetSearchResult{
				Items: []Asset{{Path: want, DownloadURL: "http://x/t"}},
			})
		}))
	defer srv.Close()

	got, err := clientFor(srv.URL).FindAsset(context.Background(), "raw-hosted", want)
	if err != nil || got == nil {
		t.Fatalf("the healthy path failed: got=%v err=%v", got, err)
	}
	if assetHits.Load() != 0 {
		t.Errorf("the assets API was walked %d time(s) even though search answered",
			assetHits.Load())
	}
}

// A GENUINELY ABSENT FILE MUST STILL BE ABSENT. The fallback recovers files the
// index cannot see; it must not start inventing ones the repository does not
// hold, or find's exit 6 stops meaning anything.
func TestAGenuinelyMissingFileIsStillMissing(t *testing.T) {
	srv, _, _ := staleIndexServer(t, []Asset{{Path: "/pkgs/other.rpm"}})
	defer srv.Close()

	got, err := clientFor(srv.URL).FindAsset(context.Background(), "yum-proxy", "/pkgs/nope.rpm")
	if err != nil {
		t.Fatalf("a missing file produced an error rather than a nil: %v", err)
	}
	if got != nil {
		t.Errorf("a file that does not exist was reported as present: %+v", got)
	}
}

// A FAILED FALLBACK MUST NEVER BE WORSE THAN NO FALLBACK.
//
// An earlier version of this file asserted the opposite - that a 403 on the
// fallback should be an error - and it was wrong. Ten existing tests failed the
// moment the fallback shipped, because their servers 404 the assets endpoint:
// a file that was genuinely absent started reporting exit 1 ("the server did
// not answer as a Nexus") instead of exit 6 ("asked and answered, not there").
//
// Search has ALREADY returned 200 with nothing, which is an authoritative
// answer. This is only a second opinion, and when a second opinion cannot be
// obtained the first one stands. Any other rule means adding a recovery path
// that breaks the people it was never meant to help: an older Nexus without the
// endpoint, or an account that may search but not list assets.
//
// The failure is not swallowed silently - it is on the -Debug1 line.
func TestAFallbackThatCannotRunKeepsTheSearchAnswer(t *testing.T) {
	for _, status := range []int{http.StatusForbidden, http.StatusNotFound,
		http.StatusInternalServerError} {
		srv := httptest.NewServer(http.HandlerFunc(
			func(w http.ResponseWriter, r *http.Request) {
				if strings.Contains(r.URL.Path, "/search/assets") {
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"items":[]}`))
					return
				}
				w.WriteHeader(status)
			}))

		c := clientFor(srv.URL)
		got, err := c.FindAsset(context.Background(), "yum-proxy", "/pkgs/thing.rpm")
		if err != nil {
			t.Errorf("HTTP %d on the fallback became a command failure: %v\n"+
				"  a genuinely missing file must still answer exit 6, not exit 1",
				status, err)
		}
		if got != nil {
			t.Errorf("HTTP %d: an asset was invented: %+v", status, got)
		}

		// The subtree listing follows the same rule.
		list, err := c.ListAssetsUnder(context.Background(), "yum-proxy", "/pkgs")
		if err != nil {
			t.Errorf("HTTP %d on the listing fallback became a failure: %v", status, err)
		}
		if len(list) != 0 {
			t.Errorf("HTTP %d: the listing invented %d asset(s)", status, len(list))
		}
		srv.Close()
	}
}
