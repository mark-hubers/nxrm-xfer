package nexus

import (
	"context"
	"crypto/sha1"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// sha1hex is what the fake's ETag carries - the same digest the real
// server was measured to put there.
func sha1hex(s string) string {
	return fmt.Sprintf("%x", sha1.Sum([]byte(s)))
}

// fakeMaven2 models what a real maven2 repository measured on 2026-09-03:
// a maven2 repo full of curl-pushed, coordinate-less assets. Search answers
// 200 with NOTHING for every spelling - that is what "maven2": {} does -
// while the content and browse endpoints work. It COUNTS search and
// assets-API hits, because the whole point of the maven2 path is that
// those endpoints are never asked.
func fakeMaven2(t *testing.T, files map[string]string) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var searchHits atomic.Int64
	mux := http.NewServeMux()

	mux.HandleFunc("/service/rest/v1/repositories/", func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, `{"name":%q,"format":"maven2","type":"hosted"}`,
			strings.TrimPrefix(r.URL.Path, "/service/rest/v1/repositories/"))
	})
	mux.HandleFunc("/service/rest/v1/search/assets", func(w http.ResponseWriter, r *http.Request) {
		searchHits.Add(1)
		_, _ = fmt.Fprint(w, `{"items":[],"continuationToken":null}`)
	})
	mux.HandleFunc("/service/rest/v1/assets", func(w http.ResponseWriter, r *http.Request) {
		searchHits.Add(1) // the full-walk door counts as a search hit too
		_, _ = fmt.Fprint(w, `{"items":[],"continuationToken":null}`)
	})

	// The content endpoint: HEAD/GET with the measured header shape -
	// Content-Length, Last-Modified, and an ETag that is the sha1.
	mux.HandleFunc("/repository/m2/", func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/repository/m2")
		body, ok := files[path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Etag", `"`+sha1hex(body)+`"`)
		w.Header().Set("Last-Modified", "Thu, 11 Jul 2024 08:07:25 GMT")
		w.Header().Set("Content-Length", fmt.Sprint(len(body)))
		if r.Method != http.MethodHead {
			_, _ = fmt.Fprint(w, body)
		}
	})

	// The browse endpoint, in the measured HTML shape: relative hrefs for
	// directories, absolute /repository/ URLs for files.
	mux.HandleFunc("/service/rest/repository/browse/m2/", func(w http.ResponseWriter, r *http.Request) {
		dir := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/service/rest/repository/browse/m2"), "/")
		subdirs := map[string]bool{}
		var rows []string
		found := false
		for p := range files {
			if !strings.HasPrefix(p, dir+"/") {
				continue
			}
			found = true
			rest := strings.TrimPrefix(p, dir+"/")
			if i := strings.Index(rest, "/"); i >= 0 {
				subdirs[rest[:i]] = true
			} else {
				rows = append(rows, `<td><a href="http://`+r.Host+`/repository/m2`+p+`">`+rest+`</a></td>`)
			}
		}
		if !found && dir != "" {
			http.NotFound(w, r)
			return
		}
		for d := range subdirs {
			rows = append(rows, `<td><a href="`+d+`/">`+d+`</a></td>`)
		}
		_, _ = fmt.Fprint(w, `<html><body><h1>Index of `+dir+`</h1>
<td><a href="../">Parent Directory</a></td>
`+strings.Join(rows, "\n")+`</body></html>`)
	})

	return httptest.NewServer(mux), &searchHits
}

func TestMaven2FindAssetIsOneDirectHEAD(t *testing.T) {
	srv, searchHits := fakeMaven2(t, map[string]string{
		"/Nightly_builds/view/23.1/thing.zip": "zip bytes",
	})
	defer srv.Close()
	c := New(srv.URL, "", "")

	a, err := c.FindAsset(context.Background(), "m2", "/Nightly_builds/view/23.1/thing.zip")
	if err != nil {
		t.Fatal(err)
	}
	if a == nil {
		t.Fatal("the asset exists and was not found")
	}
	if a.Checksum.SHA1 != sha1hex("zip bytes") {
		t.Errorf("the ETag sha1 did not reach the checksum: %q", a.Checksum.SHA1)
	}
	if a.FileSize != int64(len("zip bytes")) {
		t.Errorf("size = %d", a.FileSize)
	}
	if got := searchHits.Load(); got != 0 {
		t.Errorf("search was asked %d times on a maven2 repo - the point is zero", got)
	}
}

func TestMaven2NotFoundIsAuthoritative(t *testing.T) {
	srv, searchHits := fakeMaven2(t, map[string]string{})
	defer srv.Close()
	c := New(srv.URL, "", "")

	a, err := c.FindAsset(context.Background(), "m2", "/no/such/thing.zip")
	if err != nil {
		t.Fatal(err)
	}
	if a != nil {
		t.Fatal("found something in an empty repository")
	}
	// And crucially: the miss did NOT trigger any search or full walk.
	if got := searchHits.Load(); got != 0 {
		t.Errorf("a maven2 miss asked search %d times - the full-repo walk is back", got)
	}
}

func TestMaven2ListingCrawlsTheBrowseTreeOnly(t *testing.T) {
	srv, searchHits := fakeMaven2(t, map[string]string{
		"/Nightly_builds/view/23.1/a.zip":     "aa",
		"/Nightly_builds/view/23.1/b.zip":     "bb",
		"/Nightly_builds/view/23.2/sub/c.zip": "cc",
		"/Other_area/d.zip":                   "dd", // outside the prefix - must not appear
	})
	defer srv.Close()
	c := New(srv.URL, "", "")

	assets, err := c.ListAssetsUnder(context.Background(), "m2", "/Nightly_builds/view")
	if err != nil {
		t.Fatal(err)
	}
	if len(assets) != 3 {
		t.Fatalf("listed %d assets, want 3: %+v", len(assets), assets)
	}
	for _, a := range assets {
		if !strings.HasPrefix(a.Path, "/Nightly_builds/view/") {
			t.Errorf("the crawl escaped the prefix: %s", a.Path)
		}
		if a.Checksum.SHA1 == "" {
			t.Errorf("%s has no checksum - skip and verify would be blind", a.Path)
		}
	}
	if got := searchHits.Load(); got != 0 {
		t.Errorf("the maven2 listing asked search %d times, want 0 - never walk the repository", got)
	}
}

func TestMaven2ListingOfAMissingPrefixIsAPlainNo(t *testing.T) {
	srv, searchHits := fakeMaven2(t, map[string]string{"/somewhere/x.zip": "x"})
	defer srv.Close()
	c := New(srv.URL, "", "")

	assets, err := c.ListAssetsUnder(context.Background(), "m2", "/not/there")
	if err != nil {
		t.Fatal(err)
	}
	if len(assets) != 0 {
		t.Fatalf("listed %d assets under a prefix that does not exist", len(assets))
	}
	if got := searchHits.Load(); got != 0 {
		t.Errorf("a missing maven2 prefix asked search %d times, want 0", got)
	}
}

// The four probes of the outside maven2 review, pinned. Each was
// VERIFIED-BY-EXECUTION against the first version of the crawl.
func TestBrowseCrawlSurvivesHostilePages(t *testing.T) {
	t.Run("an absolute same-repo link OUTSIDE the root cannot escape", func(t *testing.T) {
		// A hostile page under /inside linking to /outside - built directly,
		// because the shared fake's own browse pages are honest.
		mux := http.NewServeMux()
		mux.HandleFunc("/service/rest/v1/repositories/", func(w http.ResponseWriter, r *http.Request) {
			_, _ = fmt.Fprint(w, `{"name":"m2","format":"maven2","type":"hosted"}`)
		})
		mux.HandleFunc("/service/rest/repository/browse/m2/inside/", func(w http.ResponseWriter, r *http.Request) {
			_, _ = fmt.Fprint(w, `<html><td><a href="../">Parent Directory</a></td>
<td><a href="http://`+r.Host+`/repository/m2/inside/a.zip">a.zip</a></td>
<td><a href="http://`+r.Host+`/repository/m2/outside/escape.zip">escape.zip</a></td></html>`)
		})
		mux.HandleFunc("/repository/m2/", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Etag", `"`+sha1hex("x")+`"`)
			w.Header().Set("Content-Length", "1")
		})
		hostile := httptest.NewServer(mux)
		defer hostile.Close()

		c := New(hostile.URL, "", "")
		assets, err := c.ListAssetsUnder(context.Background(), "m2", "/inside")
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range assets {
			if !strings.HasPrefix(a.Path, "/inside/") {
				t.Errorf("the crawl escaped its root: %s", a.Path)
			}
		}
		if len(assets) != 1 {
			t.Errorf("want exactly the inside file, got %d assets", len(assets))
		}
	})

	t.Run("a ./ self-link terminates instead of running to the crawl cap", func(t *testing.T) {
		mux := http.NewServeMux()
		mux.HandleFunc("/service/rest/v1/repositories/", func(w http.ResponseWriter, r *http.Request) {
			_, _ = fmt.Fprint(w, `{"name":"m2","format":"maven2","type":"hosted"}`)
		})
		hits := 0
		mux.HandleFunc("/service/rest/repository/browse/m2/", func(w http.ResponseWriter, r *http.Request) {
			hits++
			_, _ = fmt.Fprint(w, `<html><td><a href="../">Parent Directory</a></td>
<td><a href="./">.</a></td></html>`)
		})
		srv := httptest.NewServer(mux)
		defer srv.Close()

		c := New(srv.URL, "", "")
		assets, err := c.ListAssetsUnder(context.Background(), "m2", "/loop")
		if err != nil {
			t.Fatalf("a self-linking page must terminate cleanly, got: %v", err)
		}
		if len(assets) != 0 || hits > 2 {
			t.Errorf("self-link loop: %d assets, %d page fetches", len(assets), hits)
		}
	})

	t.Run("a listing over 8 MiB is a loud refusal, not an empty success", func(t *testing.T) {
		mux := http.NewServeMux()
		mux.HandleFunc("/service/rest/v1/repositories/", func(w http.ResponseWriter, r *http.Request) {
			_, _ = fmt.Fprint(w, `{"name":"m2","format":"maven2","type":"hosted"}`)
		})
		mux.HandleFunc("/service/rest/repository/browse/m2/", func(w http.ResponseWriter, r *http.Request) {
			_, _ = fmt.Fprint(w, strings.Repeat("<!-- pad -->", 1<<20))
			_, _ = fmt.Fprint(w, `<td><a href="http://`+r.Host+`/repository/m2/big/only.zip">only.zip</a></td>`)
		})
		srv := httptest.NewServer(mux)
		defer srv.Close()

		c := New(srv.URL, "", "")
		_, err := c.ListAssetsUnder(context.Background(), "m2", "/big")
		if err == nil || !strings.Contains(err.Error(), "8 MiB") {
			t.Fatalf("a truncated giant listing must refuse loudly, got err=%v", err)
		}
	})

	t.Run("a failed format lookup is survived by the browse rescue", func(t *testing.T) {
		// The routing guard swallows a format-lookup error into the search
		// chain - which is safe ONLY because browse now rescues before any
		// walk. This pins the rescue: format 401, search empty, browse
		// works, and the full-walk assets API is never consulted.
		var walkHits atomic.Int64
		mux := http.NewServeMux()
		mux.HandleFunc("/service/rest/v1/repositories/", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
		})
		mux.HandleFunc("/service/rest/v1/search/assets", func(w http.ResponseWriter, r *http.Request) {
			_, _ = fmt.Fprint(w, `{"items":[],"continuationToken":null}`)
		})
		mux.HandleFunc("/service/rest/v1/assets", func(w http.ResponseWriter, r *http.Request) {
			walkHits.Add(1)
			_, _ = fmt.Fprint(w, `{"items":[],"continuationToken":null}`)
		})
		mux.HandleFunc("/service/rest/repository/browse/m2/", func(w http.ResponseWriter, r *http.Request) {
			_, _ = fmt.Fprint(w, `<html><td><a href="../">Parent Directory</a></td>
<td><a href="http://`+r.Host+`/repository/m2/x/f.zip">f.zip</a></td></html>`)
		})
		mux.HandleFunc("/repository/m2/", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Etag", `"`+sha1hex("f")+`"`)
			w.Header().Set("Content-Length", "1")
		})
		srv := httptest.NewServer(mux)
		defer srv.Close()

		c := New(srv.URL, "", "")
		assets, err := c.ListAssetsUnder(context.Background(), "m2", "/x")
		if err != nil {
			t.Fatal(err)
		}
		if len(assets) != 1 {
			t.Fatalf("browse did not rescue the unknown-format listing: %+v", assets)
		}
		if got := walkHits.Load(); got != 0 {
			t.Errorf("the unknown-format path walked the repository %d times", got)
		}
	})
}

// The three probes of the outside crawl review: HTML entities, percent
// encoding, and spaces - each VERIFIED dropping or mangling a file before
// the crawl learned to decode hrefs the way a browser does.
func TestBrowseCrawlDecodesHrefsLikeABrowser(t *testing.T) {
	served := map[string]string{
		"/dir/foo&bar.jar":   "amp",   // appears as foo&amp;bar.jar in HTML
		"/dir/my file.zip":   "space", // appears as my%20file.zip
		"/dir/23.1/deep.zip": "deep",  // reached through a %2E-encoded dir link
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/service/rest/v1/repositories/", func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `{"name":"m2","format":"maven2","type":"hosted"}`)
	})
	mux.HandleFunc("/service/rest/repository/browse/m2/dir/23.1/", func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `<html><td><a href="../">Parent Directory</a></td>
<td><a href="http://`+r.Host+`/repository/m2/dir/23.1/deep.zip">deep.zip</a></td></html>`)
	})
	mux.HandleFunc("/service/rest/repository/browse/m2/dir/", func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `<html><td><a href="../">Parent Directory</a></td>
<td><a href="http://`+r.Host+`/repository/m2/dir/foo&amp;bar.jar">foo&amp;bar.jar</a></td>
<td><a href="http://`+r.Host+`/repository/m2/dir/my%20file.zip">my file.zip</a></td>
<td><a href="23%2E1/">23.1</a></td></html>`)
	})
	mux.HandleFunc("/repository/m2/", func(w http.ResponseWriter, r *http.Request) {
		// The real server decodes the request path; the fake mirrors that.
		body, ok := served[r.URL.Path[len("/repository/m2"):]]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Etag", `"`+sha1hex(body)+`"`)
		w.Header().Set("Content-Length", fmt.Sprint(len(body)))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	c := New(srv.URL, "", "")
	assets, err := c.ListAssetsUnder(context.Background(), "m2", "/dir")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, a := range assets {
		got[a.Path] = true
	}
	for want := range served {
		if !got[want] {
			t.Errorf("the crawl lost %s - decoded hrefs must reach the listing (got %v)", want, got)
		}
	}
}

// The browse crawl serves EVERY format now - the "works both ways" fix.
// This is the yum finding of 2026-08-26 replayed: a repository whose
// search index is empty while the repository itself serves files. The
// old chain walked the ENTIRE repository to recover; the crawl recovers
// scoped to the asked-for tree, and the full walk is never consulted.
func TestEmptyIndexOnAnyFormatRecoversViaBrowseNotTheWalk(t *testing.T) {
	var walkHits atomic.Int64
	mux := http.NewServeMux()
	mux.HandleFunc("/service/rest/v1/repositories/", func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `{"name":"r","format":"raw","type":"proxy"}`)
	})
	mux.HandleFunc("/service/rest/v1/search/assets", func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `{"items":[],"continuationToken":null}`) // the empty index
	})
	mux.HandleFunc("/service/rest/v1/assets", func(w http.ResponseWriter, r *http.Request) {
		walkHits.Add(1)
		_, _ = fmt.Fprint(w, `{"items":[],"continuationToken":null}`)
	})
	mux.HandleFunc("/service/rest/repository/browse/r/", func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `<html><td><a href="../">Parent Directory</a></td>
<td><a href="http://`+r.Host+`/repository/r/served/thing.rpm">thing.rpm</a></td></html>`)
	})
	mux.HandleFunc("/repository/r/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Etag", `"`+sha1hex("rpm bytes")+`"`)
		w.Header().Set("Content-Length", fmt.Sprint(len("rpm bytes")))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	c := New(srv.URL, "", "")
	assets, err := c.ListAssetsUnder(context.Background(), "r", "/served")
	if err != nil {
		t.Fatal(err)
	}
	if len(assets) != 1 || assets[0].Path != "/served/thing.rpm" {
		t.Fatalf("the browse crawl did not recover the served file: %+v", assets)
	}
	if got := walkHits.Load(); got != 0 {
		t.Errorf("the empty index triggered %d full-walk requests - browse should have answered first", got)
	}
}

// A refusal on the maven2 direct path is a credential answer, exit 3, the
// same as on every other path - not "something unexpected".
func TestMaven2DirectRefusalIsACredentialError(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
		}))
		c := New(srv.URL, "", "")
		if _, err := c.StatAsset(context.Background(), "m2", "com/x/a.jar"); !errors.Is(err, ErrUnauthorised) {
			t.Errorf("HTTP %d on the content HEAD: %v, want ErrUnauthorised", status, err)
		}
		if _, err := c.BrowseAssetsUnder(context.Background(), "m2", "com/x"); !errors.Is(err, ErrUnauthorised) {
			t.Errorf("HTTP %d on the browse page: %v, want ErrUnauthorised", status, err)
		}
		srv.Close()
	}
}

// The content endpoint dates a file the HTTP way. Kept as RFC 3339, like
// every search answer, so the table can turn it into local time.
func TestStatAssetDatesTheFileLikeSearchDoes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Last-Modified", "Wed, 21 Oct 2026 07:28:00 GMT")
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	a, err := New(srv.URL, "", "").StatAsset(context.Background(), "m2", "com/x/a.jar")
	if err != nil || a == nil {
		t.Fatalf("StatAsset = %v, %v", a, err)
	}
	if a.LastModified != "2026-10-21T07:28:00Z" {
		t.Errorf("LastModified = %q, want 2026-10-21T07:28:00Z", a.LastModified)
	}
}
