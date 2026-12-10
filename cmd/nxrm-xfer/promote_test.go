package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// promote and tag had NO end-to-end tests, and they are the only irreversible
// commands in the tool.
//
// Everything else here can be re-run: a push that goes wrong is fixed by
// pushing again, a pull writes to a directory you chose. A promotion moves
// artifacts between repositories on the server, and `tag delete` removes a tag
// from every component carrying it. Neither has an undo.
//
// 452 lines, two of the six commands, and the only coverage was of the query
// builder underneath them.

// fakeStaging is a Nexus that records WHICH endpoints were reached.
//
// What was asked is the point. The dangerous failures here are not wrong output
// - they are a mutating request being sent at all when it should not have been.
type fakeStaging struct {
	srv      *httptest.Server
	searches atomic.Int64
	moves    atomic.Int64
	assocs   atomic.Int64
	deletes  atomic.Int64
	lastMove atomic.Value // the raw query string of the move

	// The METHOD of the last tags/associate call, because apply and unapply
	// reach the same endpoint and differ only by POST vs DELETE. Counting
	// requests alone cannot tell them apart, so a bug that made unapply
	// ASSOCIATE - the exact opposite of what was asked, and silent, since
	// both answer 200 - would pass a count-only assertion.
	lastAssocMethod atomic.Value
}

// newFakeStaging serves `matches` from the search endpoint and accepts
// mutations. status, when not 0, is returned by every endpoint instead.
func newFakeStaging(t *testing.T, matches int, status int) *fakeStaging {
	t.Helper()
	f := &fakeStaging{}
	f.lastMove.Store("")

	write := func(w http.ResponseWriter, v any) {
		if err := json.NewEncoder(w).Encode(v); err != nil {
			t.Errorf("encode: %v", err)
		}
	}

	mux := http.NewServeMux()

	mux.HandleFunc("/service/rest/v1/search", func(w http.ResponseWriter, r *http.Request) {
		f.searches.Add(1)
		if status != 0 {
			w.WriteHeader(status)
			return
		}
		type comp struct {
			ID         string `json:"id"`
			Repository string `json:"repository"`
			Format     string `json:"format"`
			Group      string `json:"group"`
			Name       string `json:"name"`
			Version    string `json:"version"`
		}
		items := make([]comp, 0, matches)
		for i := 0; i < matches; i++ {
			items = append(items, comp{
				ID: "id", Repository: "src", Format: "raw",
				Group: "com.example", Name: "thing", Version: "1.2.3",
			})
		}
		write(w, struct {
			Items []comp `json:"items"`
		}{Items: items})
	})

	mux.HandleFunc("/service/rest/v1/staging/move/", func(w http.ResponseWriter, r *http.Request) {
		f.moves.Add(1)
		f.lastMove.Store(r.URL.RawQuery)
		if status != 0 {
			w.WriteHeader(status)
			return
		}
		write(w, map[string]any{"components": []map[string]string{{"name": "thing"}}})
	})

	mux.HandleFunc("/service/rest/v1/tags/associate/", func(w http.ResponseWriter, r *http.Request) {
		f.assocs.Add(1)
		f.lastAssocMethod.Store(r.Method)
		if status != 0 {
			w.WriteHeader(status)
			return
		}
		write(w, map[string]any{"items": []map[string]string{{"name": "thing"}}})
	})

	mux.HandleFunc("/service/rest/v1/tags/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			f.deletes.Add(1)
		}
		if status != 0 {
			w.WriteHeader(status)
			return
		}
		write(w, map[string]any{"name": "rel-1"})
	})

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if status != 0 {
			w.WriteHeader(status)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	})

	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

// THE MOST IMPORTANT TEST IN THIS FILE.
//
// A staging move with no filter moves the ENTIRE source repository, and Nexus
// reports success. That failure does not look like a failure - it looks like a
// very effective promotion, and it is discovered later by whoever finds
// unreleased artifacts in a released repository.
//
// The guard exists in two places, the command and the client. Neither had a
// test proving the request is never sent.
func TestPromoteRefusesAnEmptyFilterAndSendsNothing(t *testing.T) {
	bin := buildBinary(t)
	f := newFakeStaging(t, 3, 0)

	_, stderr, code := run(t, bin, nil, "promote",
		"-RepoServerUrl", f.srv.URL, "-To", "released", "-Anonymous")

	if code != exitUsage {
		t.Errorf("an empty filter exited %d, want %d: %s", code, exitUsage, stderr)
	}
	// The verdict matters less than this: nothing was sent.
	if n := f.moves.Load(); n != 0 {
		t.Errorf("an empty filter sent %d move request(s)", n)
	}
	if !strings.Contains(strings.ToLower(stderr), "filter") {
		t.Errorf("the error does not mention the filter: %q", stderr)
	}
}

// The positive control. A guard that refuses everything is not a guard, and the
// test above would pass with one.
func TestPromoteWithARealFilterDoesMove(t *testing.T) {
	bin := buildBinary(t)
	f := newFakeStaging(t, 3, 0)

	stdout, stderr, code := run(t, bin, nil, "promote",
		"-RepoServerUrl", f.srv.URL, "-To", "released",
		"-Repository", "src", "-Version", "1.2.3", "-Anonymous")

	if code != exitOK {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if n := f.moves.Load(); n != 1 {
		t.Errorf("sent %d move request(s), want 1", n)
	}
	if !strings.Contains(stdout, "Promoted") {
		t.Errorf("the result was not reported:\n%s", stdout)
	}
	// The filter has to reach the server, or the move is unfiltered on the wire
	// however well the flags were validated locally.
	if q := f.lastMove.Load().(string); !strings.Contains(q, "1.2.3") {
		t.Errorf("the version filter did not reach the move request: %q", q)
	}
}

// It looks BEFORE it moves, with or without -Dryrun.
//
// A promotion cannot be judged from anything local - what it touches lives
// entirely on the server - so the preview is the only way to know the filter
// was the one intended.
func TestPromoteAlwaysPreviewsBeforeMoving(t *testing.T) {
	bin := buildBinary(t)
	f := newFakeStaging(t, 2, 0)

	_, stderr, code := run(t, bin, nil, "promote",
		"-RepoServerUrl", f.srv.URL, "-To", "released",
		"-Repository", "src", "-Version", "1.2.3", "-Anonymous")
	if code != exitOK {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if f.searches.Load() == 0 {
		t.Error("the move ran without previewing what it matched")
	}
}

// -Dryrun must send no mutating request at all.
func TestPromoteDryRunMovesNothing(t *testing.T) {
	bin := buildBinary(t)
	f := newFakeStaging(t, 4, 0)

	stdout, stderr, code := run(t, bin, nil, "promote",
		"-RepoServerUrl", f.srv.URL, "-To", "released",
		"-Repository", "src", "-Version", "1.2.3", "-Anonymous", "-Dryrun")

	if code != exitOK {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if n := f.moves.Load(); n != 0 {
		t.Errorf("-Dryrun sent %d move request(s)", n)
	}
	if !strings.Contains(stdout, "Nothing was changed") {
		t.Errorf("the dry run does not say nothing changed:\n%s", stdout)
	}
	if !strings.Contains(stdout, "4 component(s)") {
		t.Errorf("the dry run does not say how many would move:\n%s", stdout)
	}
}

// A filter that matches nothing must not send a move.
//
// The exit code here is deliberate and documented - nothing to do is 0 - but
// the request must still never be sent.
//
// -IndexWait 0 because this fake has no search index and therefore no lag to
// wait out. A real promote waits indexSettleWindow before believing a zero
// match, for the reason set out at the top of cmd_promote.go; against a fake
// that answers from a fixed list, waiting only burns the test's 30s ceiling
// and proves nothing that the immediate answer does not already prove.
func TestPromoteMatchingNothingSendsNoMove(t *testing.T) {
	bin := buildBinary(t)
	f := newFakeStaging(t, 0, 0)

	stdout, _, _ := run(t, bin, nil, "promote",
		"-RepoServerUrl", f.srv.URL, "-To", "released",
		"-Repository", "src", "-Version", "9.9.9", "-Anonymous",
		"-IndexWait", "0")

	if n := f.moves.Load(); n != 0 {
		t.Errorf("a filter matching nothing sent %d move request(s)", n)
	}
	if !strings.Contains(stdout, "nothing matched") {
		t.Errorf("the run does not say the filter matched nothing:\n%s", stdout)
	}
}

// A rejected credential on a promote must exit 3, like every other command.
//
// Classify was extended to the staging and tag endpoints, and nothing exercised
// those two commands end to end.
func TestPromoteRejectedCredentialExitsThree(t *testing.T) {
	bin := buildBinary(t)
	f := newFakeStaging(t, 0, http.StatusUnauthorized)

	_, stderr, code := run(t, bin, nil, "promote",
		"-RepoServerUrl", f.srv.URL, "-To", "released",
		"-Repository", "src", "-Version", "1.2.3", "-Anonymous")

	if code != exitAuth {
		t.Errorf("a 401 on promote exited %d, want %d: %s", code, exitAuth, stderr)
	}
}

// tag apply carries the same danger as a promotion: no filter means every
// component in the repository.
func TestTagApplyRefusesAnEmptyFilterAndSendsNothing(t *testing.T) {
	bin := buildBinary(t)
	f := newFakeStaging(t, 3, 0)

	_, stderr, code := run(t, bin, nil, "tag", "apply", "rel-1",
		"-RepoServerUrl", f.srv.URL, "-Anonymous")

	if code == exitOK {
		t.Errorf("an empty filter was accepted: %s", stderr)
	}
	if n := f.assocs.Load(); n != 0 {
		t.Errorf("an empty filter sent %d associate request(s)", n)
	}
}

// The positive control for tag apply.
func TestTagApplyWithARealFilterDoesAssociate(t *testing.T) {
	bin := buildBinary(t)
	f := newFakeStaging(t, 2, 0)

	_, stderr, code := run(t, bin, nil, "tag", "apply", "rel-1",
		"-RepoServerUrl", f.srv.URL,
		"-Repository", "src", "-Version", "1.2.3", "-Anonymous")

	if code != exitOK {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if n := f.assocs.Load(); n != 1 {
		t.Errorf("sent %d associate request(s), want 1", n)
	}
}

// tag needs a subcommand, and an unknown one must not be silently ignored.
func TestTagRejectsAnUnknownSubcommand(t *testing.T) {
	bin := buildBinary(t)
	f := newFakeStaging(t, 0, 0)

	_, stderr, code := run(t, bin, nil, "tag", "frobnicate", "rel-1",
		"-RepoServerUrl", f.srv.URL, "-Anonymous")

	if code == exitOK {
		t.Error("an unknown tag subcommand was accepted")
	}
	if !strings.Contains(stderr, "frobnicate") {
		t.Errorf("the error does not name the subcommand: %q", stderr)
	}
}

// A tag subcommand that needs a name must say so rather than acting on a blank.
func TestTagRequiresANameWhereOneIsNeeded(t *testing.T) {
	bin := buildBinary(t)
	f := newFakeStaging(t, 0, 0)

	for _, sub := range []string{"get", "create", "delete", "apply"} {
		t.Run(sub, func(t *testing.T) {
			_, stderr, code := run(t, bin, nil, "tag", sub,
				"-RepoServerUrl", f.srv.URL, "-Anonymous")
			if code == exitOK {
				t.Errorf("tag %s ran without a name: %s", sub, stderr)
			}
		})
	}
	if n := f.deletes.Load(); n != 0 {
		t.Errorf("a nameless subcommand sent %d delete request(s)", n)
	}
}
