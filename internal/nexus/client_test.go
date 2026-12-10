package nexus

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mark-hubers/nxrm-xfer/internal/dbg"
	"github.com/mark-hubers/nxrm-xfer/internal/retry"
)

func TestNormaliseAssetPath(t *testing.T) {
	// Every one of these has been produced by a real caller at some point: a
	// user-typed path, a Windows walk, and a value read back from the API that
	// already carried a slash.
	cases := map[string]string{
		"team/area/file.jar":   "/team/area/file.jar",
		"/team/area/file.jar":  "/team/area/file.jar",
		"//team/area/file.jar": "/team/area/file.jar",
		`team\area\file.jar`:   "/team/area/file.jar",
		`C:\out\file.jar`:      "/C:/out/file.jar",
	}
	for in, want := range cases {
		if got := NormaliseAssetPath(in); got != want {
			t.Errorf("NormaliseAssetPath(%q) = %q, want %q", in, got, want)
		}
	}
}

// fakeNexus reproduces the behaviour that actually matters, measured against
// the live server on Aug-21-2026:
//
//   - name= returns the asset for raw, and NOTHING for yum
//   - q= is fuzzy and paged, one item per page
//
// Without the yum quirk the two-stage lookup would look like dead code.
func fakeNexus(t *testing.T, format string, assets []Asset) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		w.Header().Set("Content-Type", "application/json")

		if name := q.Get("name"); name != "" {
			out := assetSearchResult{}
			// yum: the exact-name search answers with nothing.
			if format != "yum" {
				for _, a := range assets {
					if a.Path == name {
						out.Items = append(out.Items, a)
					}
				}
			}
			if err := json.NewEncoder(w).Encode(out); err != nil {
				t.Errorf("encoding: %v", err)
			}
			return
		}

		if query := q.Get("q"); query != "" {
			// Fuzzy: match any asset whose path contains the first token.
			token := strings.SplitN(query, "-", 2)[0]
			var hits []Asset
			for _, a := range assets {
				if strings.Contains(a.Path, token) {
					hits = append(hits, a)
				}
			}
			// One item per page, so pagination is genuinely exercised.
			start := 0
			if ct := q.Get("continuationToken"); ct != "" {
				for i, a := range hits {
					if a.ID == ct {
						start = i
						break
					}
				}
			}
			out := assetSearchResult{}
			if start < len(hits) {
				out.Items = []Asset{hits[start]}
				if start+1 < len(hits) {
					out.ContinuationToken = hits[start+1].ID
				}
			}
			if err := json.NewEncoder(w).Encode(out); err != nil {
				t.Errorf("encoding: %v", err)
			}
			return
		}

		http.Error(w, "unexpected query", http.StatusBadRequest)
	}))
}

func TestFindAssetExactName(t *testing.T) {
	want := Asset{ID: "a1", Path: "/team/area/thing-1.0.jar", Checksum: Checksum{MD5: "abc"}}
	srv := fakeNexus(t, "raw", []Asset{want})
	defer srv.Close()

	c := New(srv.URL, "", "")
	// Passed WITHOUT a leading slash, as a local walk produces it.
	got, err := c.FindAsset(context.Background(), "repo", "team/area/thing-1.0.jar")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got == nil {
		t.Fatal("asset not found via exact name")
	}
	if got.Checksum.MD5 != "abc" {
		t.Errorf("checksum = %q, want abc", got.Checksum.MD5)
	}
}

func TestFindAssetFallsBackForYum(t *testing.T) {
	// The asset is on page THREE, so this fails unless the fallback both
	// triggers and follows the continuation token.
	assets := []Asset{
		{ID: "a1", Path: "/team/area/thing-1.0-other.rpm"},
		{ID: "a2", Path: "/team/area/thing-1.0-more.rpm"},
		{ID: "a3", Path: "/team/area/thing-1.0.rpm", Checksum: Checksum{MD5: "xyz"}},
	}
	srv := fakeNexus(t, "yum", assets)
	defer srv.Close()

	c := New(srv.URL, "", "")
	got, err := c.FindAsset(context.Background(), "repo", "/team/area/thing-1.0.rpm")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got == nil {
		t.Fatal("yum asset not found - the paged fallback did not work")
	}
	if got.Checksum.MD5 != "xyz" {
		t.Errorf("found the wrong asset: %s", got.Path)
	}
}

func TestFindAssetAbsentIsNotAnError(t *testing.T) {
	srv := fakeNexus(t, "raw", []Asset{{ID: "a1", Path: "/team/area/other.jar"}})
	defer srv.Close()

	c := New(srv.URL, "", "")
	got, err := c.FindAsset(context.Background(), "repo", "/team/area/missing.jar")
	if err != nil {
		t.Fatalf("absent asset produced an error: %v", err)
	}
	if got != nil {
		t.Errorf("found %q when nothing should match", got.Path)
	}
}

func TestFindAssetNeverAcceptsANearMatch(t *testing.T) {
	// q= is fuzzy, so the server WILL offer these. Accepting one would skip a
	// file that genuinely changed.
	assets := []Asset{
		{ID: "a1", Path: "/team/area/thing-1.0.jar.md5"},
		{ID: "a2", Path: "/team/area/other/thing-1.0.jar"},
		{ID: "a3", Path: "/team/area/thing-1.0.jar.sha1"},
	}
	srv := fakeNexus(t, "yum", assets)
	defer srv.Close()

	c := New(srv.URL, "", "")
	got, err := c.FindAsset(context.Background(), "repo", "/team/area/thing-1.0.jar")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != nil {
		t.Errorf("accepted a near match: %q", got.Path)
	}
}

func TestAnonymousSendsNoCredentials(t *testing.T) {
	var sawAuth bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			sawAuth = true
		}
		if err := json.NewEncoder(w).Encode(assetSearchResult{}); err != nil {
			t.Errorf("encoding: %v", err)
		}
	}))
	defer srv.Close()

	c := New(srv.URL, "", "")
	if !c.Anonymous() {
		t.Error("client with no credentials does not report itself anonymous")
	}
	if _, err := c.FindAsset(context.Background(), "repo", "/x/y.jar"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if sawAuth {
		t.Error("anonymous client sent an Authorization header")
	}

	// And the control: with credentials it MUST send one, or the anonymous
	// check above proves nothing.
	sawAuth = false
	c2 := New(srv.URL, "user", "pass")
	if c2.Anonymous() {
		t.Error("client with credentials reports itself anonymous")
	}
	if _, err := c2.FindAsset(context.Background(), "repo", "/x/y.jar"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !sawAuth {
		t.Error("authenticated client sent no Authorization header")
	}
}

// A server error must NOT look like "the asset is not there".
//
// Raised by a multi-provider review: getJSON returns a nil error for any
// non-200, so FindAsset treated 401, 403 and 500 as absence. The caller then
// concludes the file needs uploading and re-uploads it - or worse, on the pull
// side, decides a file it cannot see needs downloading.
//
// This is the defect shape this project keeps finding: a check whose two sides
// cannot disagree. "Not found" and "I was not allowed to look" must be
// different answers.
func TestFindAssetDoesNotTreatAnErrorAsAbsence(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusInternalServerError} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
			if _, err := w.Write([]byte(`{"message":"nope"}`)); err != nil {
				t.Errorf("writing body: %v", err)
			}
		}))

		c := New(srv.URL, "user", "pass")
		got, err := c.FindAsset(context.Background(), "repo", "/x/y.jar")
		srv.Close()

		if err == nil {
			t.Errorf("HTTP %d returned no error - indistinguishable from the asset being absent", status)
		}
		if got != nil {
			t.Errorf("HTTP %d returned an asset", status)
		}
	}
}

// listServer pages an asset list one item at a time, so pagination is exercised.
func listServer(t *testing.T, assets []Asset) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := 0
		if ct := r.URL.Query().Get("continuationToken"); ct != "" {
			for i, a := range assets {
				if a.ID == ct {
					start = i
					break
				}
			}
		}
		out := assetSearchResult{}
		if start < len(assets) {
			out.Items = []Asset{assets[start]}
			if start+1 < len(assets) {
				out.ContinuationToken = assets[start+1].ID
			}
		}
		if err := json.NewEncoder(w).Encode(out); err != nil {
			t.Errorf("encoding: %v", err)
		}
	}))
}

func TestListAssetsUnderIncludesSubfolders(t *testing.T) {
	// The real case: the requested folder holds NO files of its own, only
	// subfolders. group= returns nothing for this, which is why listing and
	// filtering on the path is the only way to get a subtree.
	assets := []Asset{
		{ID: "1", Path: "/area/org/a/1.0/thing.jar"},
		{ID: "2", Path: "/area/org/a/2.0/thing.jar"},
		{ID: "3", Path: "/area/other/thing.jar"},
	}
	srv := listServer(t, assets)
	defer srv.Close()

	got, err := New(srv.URL, "", "").ListAssetsUnder(context.Background(), "repo", "area/org")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d assets, want 2 (the two under org, across different subfolders)", len(got))
	}
	// Spanning more than one subfolder is the whole point.
	if got[0].Path == got[1].Path {
		t.Error("returned the same asset twice")
	}
}

func TestListAssetsUnderDoesNotMatchASiblingWithTheSamePrefix(t *testing.T) {
	// "lib" must not also match "libexec". Without the trailing slash on the
	// prefix it would, and a folder pull would quietly drag in a sibling tree.
	assets := []Asset{
		{ID: "1", Path: "/area/lib/thing.jar"},
		{ID: "2", Path: "/area/libexec/other.jar"},
	}
	srv := listServer(t, assets)
	defer srv.Close()

	got, err := New(srv.URL, "", "").ListAssetsUnder(context.Background(), "repo", "area/lib")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d assets, want 1 - libexec must not match lib", len(got))
	}
	if got[0].Path != "/area/lib/thing.jar" {
		t.Errorf("matched the wrong asset: %s", got[0].Path)
	}
}

func TestListAssetsUnderTreatsAnErrorAsAnError(t *testing.T) {
	// An empty folder and a refused request must not look the same. Returning
	// nothing on a 403 would make a permissions failure report success having
	// moved nothing.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()

	if _, err := New(srv.URL, "u", "p").ListAssetsUnder(context.Background(), "repo", "area"); err == nil {
		t.Error("HTTP 403 returned no error - indistinguishable from an empty folder")
	}
}

// groupAwareListServer behaves like a Nexus that understands a trailing
// wildcard on group= as a prefix filter, when honourGroup is true. With it
// false, group= is ignored entirely - standing in for an older Nexus, or one
// whose wildcard behaves differently - which is what lets the fallback test
// below prove the old full-walk behaviour still fires when the fast path
// cannot answer.
//
// THE GROUP IS THE ASSET'S DIRECTORY, NOT ITS PATH. The first version of
// this fake matched the wildcard against a.Path, which is not what Nexus
// does, and that gap is exactly what let a real bug through: group=/x/*
// does not match an asset whose group is exactly /x (a file directly in the
// folder), and a fake matching paths could never show that. Caught live
// 2026-09-02 - pull -Recurse silently delivered 1 of 3 files. This fake now
// derives the group the way Nexus stores it (the path's directory) and
// matches the wildcard against THAT, so the direct-children regression test
// below fails on the broken query form instead of passing vacuously.
func groupAwareListServer(t *testing.T, assets []Asset, honourGroup bool) (*httptest.Server, *int32) {
	t.Helper()
	var requests int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&requests, 1)
		pool := assets
		if honourGroup {
			if group := r.URL.Query().Get("group"); group != "" {
				var filtered []Asset
				for _, a := range assets {
					g := path.Dir(a.Path)
					match := false
					if strings.HasSuffix(group, "*") {
						match = strings.HasPrefix(g, strings.TrimSuffix(group, "*"))
					} else {
						match = g == group
					}
					if match {
						filtered = append(filtered, a)
					}
				}
				pool = filtered
			}
		}
		start := 0
		if ct := r.URL.Query().Get("continuationToken"); ct != "" {
			for i, a := range pool {
				if a.ID == ct {
					start = i
					break
				}
			}
		}
		out := assetSearchResult{}
		if start < len(pool) {
			out.Items = []Asset{pool[start]}
			if start+1 < len(pool) {
				out.ContinuationToken = pool[start+1].ID
			}
		}
		if err := json.NewEncoder(w).Encode(out); err != nil {
			t.Errorf("encoding: %v", err)
		}
	}))
	return srv, &requests
}

func TestListAssetsUnderTakesTheNarrowedPathWhenTheServerHonoursIt(t *testing.T) {
	// Three assets under the wanted prefix, fifty unrelated ones elsewhere -
	// standing in for a small subtree inside a large repository, which is the
	// real case this exists for: a scoped find or pull that used to walk the
	// whole repository page by page. If the narrowed group= query is honoured,
	// the walk must only ever see the three matching items.
	assets := []Asset{
		{ID: "1", Path: "/area/org/a/1.0/thing.jar"},
		{ID: "2", Path: "/area/org/a/2.0/thing.jar"},
		{ID: "3", Path: "/area/org/a/3.0/thing.jar"},
	}
	for i := 0; i < 50; i++ {
		assets = append(assets, Asset{
			ID:   fmt.Sprintf("noise-%d", i),
			Path: fmt.Sprintf("/area/other/%d.jar", i),
		})
	}
	srv, requests := groupAwareListServer(t, assets, true)
	defer srv.Close()

	got, err := New(srv.URL, "", "").ListAssetsUnder(context.Background(), "repo", "area/org/a")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("got %d assets, want 3", len(got))
	}
	// A full walk of 53 assets, one per page like listServer, would take at
	// least 53 requests. The narrowed pass should need only a handful.
	if n := atomic.LoadInt32(requests); n > 6 {
		t.Errorf("made %d requests - the narrowed path should not have paged "+
			"through the 50 unrelated assets", n)
	}
}

func TestListAssetsUnderFallsBackWhenTheServerIgnoresTheWildcard(t *testing.T) {
	// Same shape, but the server does not honour group= at all. The narrowed
	// pass must come back empty and the function must still find the right
	// answer by paging everything - exactly what it did before the narrowed
	// pass existed, so an unsupported server never loses correctness, only
	// the speed-up.
	assets := []Asset{
		{ID: "1", Path: "/area/org/a/1.0/thing.jar"},
		{ID: "2", Path: "/area/other/thing.jar"},
	}
	srv, _ := groupAwareListServer(t, assets, false)
	defer srv.Close()

	got, err := New(srv.URL, "", "").ListAssetsUnder(context.Background(), "repo", "area/org")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d assets, want 1", len(got))
	}
	if got[0].Path != "/area/org/a/1.0/thing.jar" {
		t.Errorf("matched the wrong asset: %s", got[0].Path)
	}
}

// TestListAssetsUnderTrustsAnIncompleteAnswerFromTheIndex pins a KNOWN
// LIMITATION found by review 2026-09-01, not a bug this commit introduces.
//
// Both the narrowed group= query and the full-walk fallback read Nexus's
// search INDEX, and this function has always trusted any non-empty answer as
// complete - the assets-API fallback (listAssetsUnderViaAssetsAPI) is gated
// on len(out) == 0, never on "was this complete". If the index is
// incompletely populated for a prefix (replication lag on a just-uploaded
// asset is the documented cause elsewhere in this codebase), a caller gets a
// silently PARTIAL result with no error - and, per the second subtest below,
// this was equally true of the full-walk-only code before the narrowed path
// existed, so the narrowed path did not introduce it.
//
// This test exists to make that gap visible rather than let it be
// rediscovered as a surprise. It is not a regression test for a fix: there is
// no fix here, because search results alone cannot distinguish "the index has
// nothing under this prefix" from "the index has less than reality under this
// prefix". Closing it needs a different signal than this function has access
// to.
func TestListAssetsUnderTrustsAnIncompleteAnswerFromTheIndex(t *testing.T) {
	trueAssets := []Asset{
		{ID: "1", Path: "/area/org/a/1.0/thing.jar"},
		{ID: "2", Path: "/area/org/a/2.0/thing.jar"},
	}

	t.Run("narrowed path", func(t *testing.T) {
		// The server HONOURS group=, but its index is missing one of the two
		// real assets - standing in for replication lag on a recent upload.
		indexSees := trueAssets[:1]
		srv, _ := groupAwareListServer(t, indexSees, true)
		defer srv.Close()

		got, err := New(srv.URL, "", "").ListAssetsUnder(context.Background(), "repo", "area/org/a")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		// Pinning today's behaviour: 1, not 2. If this ever becomes 2 without
		// the server actually returning both, something started cross-checking
		// the index and this test - and the comment above it - should be
		// updated to say so.
		if len(got) != 1 {
			t.Fatalf("got %d assets, want 1 (pinning the known-incomplete answer, "+
				"not the true count of 2)", len(got))
		}
	})

	t.Run("full-walk fallback path", func(t *testing.T) {
		// The server does NOT honour group=, so the narrowed pass returns
		// empty and the fallback pages the whole repository - and that
		// listing is ITSELF missing one of the two real assets. This is the
		// pre-2026-09-01 behaviour exactly, reproduced to prove the gap is
		// not new.
		indexSees := trueAssets[:1]
		srv, _ := groupAwareListServer(t, indexSees, false)
		defer srv.Close()

		got, err := New(srv.URL, "", "").ListAssetsUnder(context.Background(), "repo", "area/org/a")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(got) != 1 {
			t.Fatalf("got %d assets, want 1 (same known limitation via the "+
				"full-walk path, which predates the narrowed one)", len(got))
		}
	})
}

// TestListAssetsUnderIncludesDirectChildrenOfThePrefix reproduces the live
// failure of 2026-09-02, exactly: a folder holding BOTH a file directly in it
// AND a subfolder. The narrowed query's first form (group=<prefix>/* - slash
// then star) matched only the subfolder's assets, returned a non-empty set,
// and the full-walk fallback therefore never fired - so pull -Recurse
// delivered a silently partial tree with exit 0, against the real server,
// on the /examples fixture pushed minutes earlier. The fixed form
// (group=<prefix>* - no slash) matches the exact group too.
//
// This test FAILS against the broken query form now that the fake server
// models Nexus's real semantics (group = the asset's directory, wildcard
// matched against that), which the earlier path-matching fake could not do.
func TestListAssetsUnderIncludesDirectChildrenOfThePrefix(t *testing.T) {
	assets := []Asset{
		{ID: "1", Path: "/examples/hello.txt"},        // group /examples - the one the bug lost
		{ID: "2", Path: "/examples/tree/one.txt"},     // group /examples/tree
		{ID: "3", Path: "/examples/tree/sub/two.txt"}, // group /examples/tree/sub
	}
	srv, _ := groupAwareListServer(t, assets, true)
	defer srv.Close()

	got, err := New(srv.URL, "", "").ListAssetsUnder(context.Background(), "repo", "examples")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(got) != 3 {
		var paths []string
		for _, a := range got {
			paths = append(paths, a.Path)
		}
		t.Fatalf("got %d assets, want 3 - a file directly in the prefix folder "+
			"must not be lost to the narrowed query. Returned: %v", len(got), paths)
	}
}

// TestListAssetsUnderEdgePrefixes pins two shapes an external review measured
// as working but found unpinned: the ROOT prefix (which turns the narrowed
// query into group=* and must return everything), and a prefix carrying
// characters that URL-encoding could mangle (+, space). Behaviour was
// verified by hand first; these exist so it cannot drift silently.
func TestListAssetsUnderEdgePrefixes(t *testing.T) {
	t.Run("root prefix returns everything", func(t *testing.T) {
		assets := []Asset{
			{ID: "1", Path: "/a/one.txt"},
			{ID: "2", Path: "/b/two.txt"},
			{ID: "3", Path: "/three.txt"},
		}
		srv, _ := groupAwareListServer(t, assets, true)
		defer srv.Close()

		got, err := New(srv.URL, "", "").ListAssetsUnder(context.Background(), "repo", "/")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(got) != 3 {
			t.Fatalf("got %d assets, want all 3 for the root prefix", len(got))
		}
	})

	t.Run("plus and space in the prefix survive encoding", func(t *testing.T) {
		assets := []Asset{
			{ID: "1", Path: "/a+b c/thing.txt"},
			{ID: "2", Path: "/unrelated/other.txt"},
		}
		srv, _ := groupAwareListServer(t, assets, true)
		defer srv.Close()

		got, err := New(srv.URL, "", "").ListAssetsUnder(context.Background(), "repo", "a+b c")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(got) != 1 || got[0].Path != "/a+b c/thing.txt" {
			t.Fatalf("got %v, want exactly the one asset under the odd prefix", got)
		}
	})
}

// TestListAssetsUnderLogsASummaryAtDebug1 pins the -Debug1 summary line added
// 2026-09-01. Mark's ask: -Debug1/-Debug2 should tell a person or an AI
// whether -Recurse took the cheap narrowed path or paid for the full walk,
// without them having to count raw GET lines by hand. This drives the real
// logging path, not just a string built by hand, so a change to the wording
// or a dropped log.D1 call breaks this rather than going unnoticed.
func TestListAssetsUnderLogsASummaryAtDebug1(t *testing.T) {
	assets := []Asset{
		{ID: "1", Path: "/area/org/a/1.0/thing.jar"},
		{ID: "2", Path: "/area/org/a/2.0/thing.jar"},
	}
	srv, _ := groupAwareListServer(t, assets, true)
	defer srv.Close()

	c := New(srv.URL, "", "")
	var buf bytes.Buffer
	c.Debug = &dbg.Writer{Level: dbg.Flow, Out: &buf}

	if _, err := c.ListAssetsUnder(context.Background(), "repo", "area/org/a"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	out := buf.String()
	t.Logf("captured -Debug1 output:\n%s", out)
	if !strings.Contains(out, "narrowed listing under") {
		t.Errorf("-Debug1 output did not name which pass ran (narrowed):\n%s", out)
	}
	if !strings.Contains(out, "2 asset(s) matched") {
		t.Errorf("-Debug1 output did not report the match count:\n%s", out)
	}
	if !strings.Contains(out, "page(s)") {
		t.Errorf("-Debug1 output did not report a page count:\n%s", out)
	}
}

// TestFindAssetByQueryLogsASummaryAtDebug1 is the same proof for the q=
// fallback FindAsset falls into on EVERY maven2 and yum lookup - the path
// that took over two minutes for a single real maven2 file, measured live
// 2026-09-01 against a real repository. yum is used here because it is
// the format the existing fakeNexus test double already models correctly;
// the fallback code path itself does not know or care which format sent it
// there.
func TestFindAssetByQueryLogsASummaryAtDebug1(t *testing.T) {
	assets := []Asset{
		{ID: "a1", Path: "/team/area/thing-1.0-other.rpm"},
		{ID: "a2", Path: "/team/area/thing-1.0-more.rpm"},
		{ID: "a3", Path: "/team/area/thing-1.0.rpm", Checksum: Checksum{MD5: "xyz"}},
	}
	srv := fakeNexus(t, "yum", assets)
	defer srv.Close()

	c := New(srv.URL, "", "")
	var buf bytes.Buffer
	c.Debug = &dbg.Writer{Level: dbg.Flow, Out: &buf}

	got, err := c.FindAsset(context.Background(), "repo", "/team/area/thing-1.0.rpm")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got == nil {
		t.Fatal("asset not found - the fallback is broken, not just unlogged")
	}

	out := buf.String()
	t.Logf("captured -Debug1 output:\n%s", out)
	if !strings.Contains(out, "q= fallback for /team/area/thing-1.0.rpm") {
		t.Errorf("-Debug1 output did not name the q= fallback summary:\n%s", out)
	}
	if !strings.Contains(out, "found on page 3 of 3 checked") {
		t.Errorf("-Debug1 output did not report the real page count "+
			"(the asset is on page 3 of this fixture):\n%s", out)
	}
	if !strings.Contains(out, "EVERY yum or maven2 asset") {
		t.Errorf("-Debug1 output did not name maven2 alongside yum in the "+
			"fallback explanation - this is the exact claim measured live "+
			"2026-09-01 against a real maven2 repository:\n%s", out)
	}
}

// FetchAsset - the self-update download - is retried like every other
// request: one 503, then the file.
func TestFetchAssetRetriesATransientFailure(t *testing.T) {
	var gets atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if gets.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		fmt.Fprint(w, "the bytes")
	}))
	defer srv.Close()

	c := New(srv.URL, "", "")
	c.Retry = retry.Policy{Attempts: 3, Schedule: []time.Duration{time.Millisecond}}
	body, err := c.FetchAsset(context.Background(), &Asset{Path: "/t/SHA256SUMS", DownloadURL: srv.URL + "/t/SHA256SUMS"})
	if err != nil {
		t.Fatalf("FetchAsset: %v", err)
	}
	if string(body) != "the bytes" {
		t.Errorf("body %q", body)
	}
	if n := gets.Load(); n != 2 {
		t.Errorf("%d requests, want 2", n)
	}
}
