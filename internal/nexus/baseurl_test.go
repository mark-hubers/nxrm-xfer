package nexus

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// A base URL that was pasted rather than typed.
func TestNormaliseBaseURL(t *testing.T) {
	for _, c := range []struct {
		name string
		in   string
		want string
	}{
		{"already correct", "https://host/nexus", "https://host/nexus"},
		{"root", "https://host", "https://host"},
		{
			// Jetty 12, from Nexus 3.81, parses URLs strictly. A base ending
			// in "/" builds "//service/rest/..." and is rejected outright
			// where older versions accepted it.
			name: "trailing slash, which now 404s on its own",
			in:   "https://host/nexus/",
			want: "https://host/nexus",
		},
		{"several trailing slashes", "https://host/nexus///", "https://host/nexus"},
		{"whitespace from a copy and paste", "  https://host/nexus  ", "https://host/nexus"},
		{
			name: "copied out of the browser address bar",
			in:   "https://host/nexus/#browse/browse:raw-prod",
			want: "https://host/nexus",
		},
		{
			name: "copied from the API docs or a curl line",
			in:   "https://host/nexus/service/rest/v1/repositories",
			want: "https://host/nexus",
		},
		{
			name: "copied from a download URL",
			in:   "https://host/nexus/repository/raw-prod/a/b.tar.gz",
			want: "https://host/nexus",
		},
		{
			name: "a query string on a pasted API call",
			in:   "https://host/nexus/service/rest/v1/search?repository=r",
			want: "https://host/nexus",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := NormaliseBaseURL(c.in); got != c.want {
				t.Errorf("NormaliseBaseURL(%q) = %q, want %q", c.in, got, c.want)
			}
		})
	}
}

// The thing the whole exercise is for: a trailing slash must never survive into
// a request as "//".
//
// This is the shape Jetty 12 rejects, so it is not a cosmetic issue any more.
func TestATrailingSlashNeverProducesADoubleSlash(t *testing.T) {
	var asked atomic.Value
	asked.Store("")

	srv := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			asked.Store(r.URL.Path)
			w.WriteHeader(http.StatusOK)
			if _, err := w.Write([]byte(`{"name":"r","format":"raw","type":"hosted"}`)); err != nil {
				t.Errorf("write: %v", err)
			}
		}))
	defer srv.Close()

	c := New(srv.URL+"/", "", "")
	if _, err := c.GetRepository(context.Background(), "r"); err != nil {
		t.Fatal(err)
	}
	if path := asked.Load().(string); strings.HasPrefix(path, "//") {
		t.Errorf("the request path doubled its slash: %q", path)
	}
}

// The correction itself: root 404s, /nexus answers, so /nexus is adopted.
func TestAWrongContextPathIsDetectedAndCorrected(t *testing.T) {
	var probes, served atomic.Int64

	mux := http.NewServeMux()
	// Everything under /nexus works.
	mux.HandleFunc("/nexus/service/rest/v1/status", func(w http.ResponseWriter, r *http.Request) {
		probes.Add(1)
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/nexus/service/rest/v1/repositories/", func(w http.ResponseWriter, r *http.Request) {
		served.Add(1)
		if _, err := w.Write([]byte(`{"name":"r","format":"raw","type":"hosted"}`)); err != nil {
			t.Errorf("write: %v", err)
		}
	})
	// Anything else is a 404, like a Nexus served under a context path.
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// Deliberately WITHOUT the context path.
	c := New(srv.URL, "", "")
	repo, err := c.GetRepository(context.Background(), "r")
	if err != nil {
		t.Fatalf("the wrong context path was not recovered: %v", err)
	}
	if repo.Name != "r" {
		t.Errorf("repository = %+v", repo)
	}
	if probes.Load() != 1 {
		t.Errorf("probed %d times, want exactly 1", probes.Load())
	}
	// And it stuck, so later calls do not re-probe.
	if !strings.HasSuffix(c.base(), "/nexus") {
		t.Errorf("the corrected base was not kept: %q", c.base())
	}
}

// The other direction: /nexus was given, the server is at root.
func TestAnUnneededContextPathIsAlsoCorrected(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/service/rest/v1/status", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/service/rest/v1/repositories/", func(w http.ResponseWriter, r *http.Request) {
		if _, err := w.Write([]byte(`{"name":"r","format":"raw","type":"hosted"}`)); err != nil {
			t.Errorf("write: %v", err)
		}
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	c := New(srv.URL+"/nexus", "", "")
	if _, err := c.GetRepository(context.Background(), "r"); err != nil {
		t.Fatalf("an unneeded context path was not recovered: %v", err)
	}
	if strings.HasSuffix(c.base(), "/nexus") {
		t.Errorf("the base was not corrected: %q", c.base())
	}
}

// THE CONTROL THAT MATTERS MOST: a real 404 must stay a real 404.
//
// The correction exists to explain a wrong URL, not to make missing things look
// present. A server that answers on the configured path and simply does not
// have the repository must not be second-guessed.
func TestAGenuineNotFoundIsNotTreatedAsAContextPathProblem(t *testing.T) {
	var probes atomic.Int64

	mux := http.NewServeMux()
	mux.HandleFunc("/service/rest/v1/status", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	// The alternate path answers NOTHING - there is no Nexus under /nexus here.
	mux.HandleFunc("/nexus/", func(w http.ResponseWriter, r *http.Request) {
		probes.Add(1)
		w.WriteHeader(http.StatusNotFound)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	c := New(srv.URL, "", "")
	_, err := c.GetRepository(context.Background(), "missing")
	if err == nil {
		t.Fatal("a missing repository was reported as found")
	}
	if !strings.Contains(err.Error(), "404") {
		t.Errorf("the error lost the status: %v", err)
	}
	// It asked once and accepted the answer.
	if probes.Load() > 1 {
		t.Errorf("probed %d times for a genuine 404", probes.Load())
	}
}

// It gives up after ONE attempt, whatever the outcome.
//
// Without this, every genuine not-found in a long run pays an extra request,
// and `find` is meant to be cheap.
func TestTheContextPathIsOnlyEverProbedOnce(t *testing.T) {
	var probes atomic.Int64

	mux := http.NewServeMux()
	mux.HandleFunc("/nexus/service/rest/v1/status", func(w http.ResponseWriter, r *http.Request) {
		probes.Add(1)
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/nexus/service/rest/v1/repositories/", func(w http.ResponseWriter, r *http.Request) {
		// Corrected, and STILL a 404 - the repository really is not there.
		w.WriteHeader(http.StatusNotFound)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	c := New(srv.URL, "", "")
	for i := 0; i < 3; i++ {
		if _, err := c.GetRepository(context.Background(), "nope"); err == nil {
			t.Fatal("a missing repository was reported as found")
		}
	}
	if probes.Load() != 1 {
		t.Errorf("probed %d times across three calls, want exactly 1", probes.Load())
	}
}

// A 401 on the probe still proves the path is right.
//
// The server is answering as a Nexus rather than as a 404, which is the only
// question being asked here. Refusing to adopt the path because the credential
// is wrong would report a URL problem for a credential problem.
func TestAnUnauthorisedProbeStillConfirmsThePath(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/nexus/service/rest/v1/status", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	})
	mux.HandleFunc("/nexus/service/rest/v1/repositories/", func(w http.ResponseWriter, r *http.Request) {
		if _, err := w.Write([]byte(`{"name":"r","format":"raw","type":"hosted"}`)); err != nil {
			t.Errorf("write: %v", err)
		}
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	c := New(srv.URL, "", "")
	if _, err := c.GetRepository(context.Background(), "r"); err != nil {
		t.Fatalf("a 401 on the probe blocked the correction: %v", err)
	}
	if !strings.HasSuffix(c.base(), "/nexus") {
		t.Errorf("the path was not adopted: %q", c.base())
	}
}

// CONCURRENT WORKERS MUST ALL GET THE CORRECTION, NOT JUST THE ONE THAT FOUND
// IT.
//
// The context-path fix probes once per client, which is right. What was wrong
// was what happened to everybody else: a caller arriving while the probe was in
// flight was told there was nothing to retry, and handed its own 404 back to
// its caller as a normal response - microseconds before the corrected base
// landed.
//
// push and pull run -Concurrency workers in parallel and a wrong /nexus prefix
// is exactly the typo this feature exists to absorb, so the failure fired
// precisely where the feature was needed most. Measured with eight goroutines
// against a server that answers only on /nexus:
//
//	probes=1  wrongHits=8  failed=7 of 8
//
// The existing TestTheContextPathIsOnlyEverProbedOnce calls the client three
// times SEQUENTIALLY, so it could never see this. This one runs them at once.
func TestEveryConcurrentCallerGetsTheContextPathCorrection(t *testing.T) {
	const workers = 8

	var probes, wrongHits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			// Only the /nexus base answers anything.
			if !strings.HasPrefix(r.URL.Path, "/nexus/") {
				wrongHits.Add(1)
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if strings.HasSuffix(r.URL.Path, "/status") {
				probes.Add(1)
				w.WriteHeader(http.StatusOK)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(
				`{"items":[{"path":"/x","downloadUrl":"http://d/x"}]}`))
		}))
	defer srv.Close()

	// The base is missing its /nexus, which is the whole trigger.
	c := &Client{BaseURL: srv.URL, HTTP: srv.Client()}

	// A barrier, so the workers genuinely collide on the 404 rather than
	// arriving in a comfortable line. Without this the test can pass by luck.
	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make([]error, workers)
	got := make([]*Asset, workers)

	for i := range workers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			got[i], errs[i] = c.FindAsset(context.Background(), "repo", "/x")
		}(i)
	}
	close(start)
	wg.Wait()

	failed := 0
	for i, err := range errs {
		if err != nil {
			failed++
			t.Errorf("worker %d got an error instead of the correction: %v", i, err)
			continue
		}
		if got[i] == nil {
			failed++
			t.Errorf("worker %d found nothing, so its 404 was accepted as final", i)
		}
	}
	if failed > 0 {
		t.Errorf("%d of %d workers lost the context-path race", failed, workers)
	}

	// The correction must still be probed exactly ONCE. Fixing the race by
	// letting every worker probe would trade a correctness bug for a thundering
	// herd against the status endpoint.
	if p := probes.Load(); p != 1 {
		t.Errorf("the status endpoint was probed %d times, want exactly 1", p)
	}
}

// A 404 THAT IS ALREADY ON THE CORRECTED BASE MUST NOT BE CORRECTED AGAIN.
//
// One of the two bases is a PREFIX of the other - that is what adding or
// removing /nexus means - so "does this URL carry the old base" is true of a
// corrected URL too. Asking it that way built /nexus/nexus/service/..., which
// 404s, which comes back for another correction. The suite caught it as a
// 60-second hang with url.Parse working on a 158 KB URL.
//
// That is a WORSE failure than the race it was added to fix: seven workers
// reporting a real error, versus one worker looping until something gives.
// Pinned by walking a real client through the whole sequence rather than
// calling the helper directly, because the loop only exists once do() feeds
// the rewritten URL back in.
func TestACorrectedURLIsNotCorrectedTwice(t *testing.T) {
	var probes, deepest atomic.Int64

	mux := http.NewServeMux()
	mux.HandleFunc("/nexus/service/rest/v1/status", func(w http.ResponseWriter, r *http.Request) {
		probes.Add(1)
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		// Count how many times /nexus appears. Growth here IS the bug, and it
		// is visible long before the URL gets big enough to hang anything.
		if n := int64(strings.Count(r.URL.Path, "/nexus")); n > deepest.Load() {
			deepest.Store(n)
		}
		w.WriteHeader(http.StatusNotFound)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	c := New(srv.URL, "", "")

	// Several calls, each 404ing even after the correction, and each one
	// arriving with baseTried already set - the path that loops.
	for i := range 4 {
		if _, err := c.GetRepository(context.Background(), "nope"); err == nil {
			t.Fatalf("call %d: a missing repository was reported as found", i)
		}
	}

	if d := deepest.Load(); d > 1 {
		t.Errorf("the context path was stacked %d deep - the correction is being "+
			"re-applied to an already-corrected URL", d)
	}
	if p := probes.Load(); p != 1 {
		t.Errorf("probed %d times, want exactly 1", p)
	}
}

// promote AND tag DO self-correct the context path, and -AiHelp said they did
// not.
//
// The claim was: "The correction does not fire on promote or tag... Run any
// read first - a whoami is enough." Measured 2026-08-30, it is false, and this
// test is why the doc can now say so with confidence.
//
// The reason is a design decision made elsewhere: every mutating command
// PREVIEWS first, even without -Dryrun. A preview is a GET, a GET goes through
// do(), and do() is exactly where the 404-triggered correction lives. So by
// the time StagingMove issues its POST, base() has already been corrected.
//
// That doc read as accurate before "preview before every mutation" was added
// and was never revisited. It is the worst place for a stale claim: an agent
// following it adds a pointless warm-up command, and - worse - one that sees
// no warning and a working promote may conclude its URL was right all along,
// when the tool quietly fixed it.
func TestPromoteSelfCorrectsTheContextPath(t *testing.T) {
	var status, search, move atomic.Int64

	srv := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			// Only the /nexus base answers, which is the misconfiguration.
			if !strings.HasPrefix(r.URL.Path, "/nexus/") {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			switch {
			case strings.HasSuffix(r.URL.Path, "/status"):
				status.Add(1)
				w.WriteHeader(http.StatusOK)
			case strings.Contains(r.URL.Path, "/search"):
				search.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(
					`{"items":[{"id":"c1","repository":"src","group":"/x","name":"/x/f","format":"raw"}]}`))
			case strings.Contains(r.URL.Path, "/staging/move/"):
				move.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"data":[]}`))
			default:
				w.WriteHeader(http.StatusOK)
			}
		}))
	defer srv.Close()

	// Base URL deliberately missing /nexus.
	c := New(srv.URL, "", "")
	q := NewQuery().Repository("src").Group("/x")

	// Exactly the sequence runPromote makes: preview, then move.
	matches, err := c.PreviewMatches(context.Background(), q)
	if err != nil {
		t.Fatalf("the preview failed: %v", err)
	}
	if len(matches) != 1 {
		t.Fatalf("the preview matched %d, want 1", len(matches))
	}
	if _, err := c.StagingMove(context.Background(), "dest", q); err != nil {
		t.Fatalf("the move failed: %v", err)
	}

	if move.Load() != 1 {
		t.Errorf("the move did not reach the corrected base (move hits=%d)", move.Load())
	}
	if status.Load() != 1 {
		t.Errorf("the context-path probe ran %d times, want exactly 1", status.Load())
	}
	if !strings.HasSuffix(c.base(), "/nexus") {
		t.Errorf("the base was not corrected: %q", c.base())
	}
}
