package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mark-hubers/nxrm-xfer/internal/nexus"
)

// The search index lags a write, and promote used to believe it.
//
// These tests exist because the live test failed the same way on runs
// 33803557470 and 34626797021 and read as a wrong filter both times. The
// measurement that settled it is written out at the top of cmd_promote.go: a
// tag association confirmed at 20:40:39.39 was invisible to a tag-filtered
// search 130ms later and visible 21.8 seconds later.
//
// The fake below is the smallest thing that can reproduce that, because the
// existing fakeStaging cannot: it answers every search from a fixed list, so
// a component can never be late and can never MOVE. Both of those are the
// behaviour under test.

// laggyNexus is a fake Nexus whose search index is behind its repository, and
// whose staging move actually relocates the component.
//
// hideFor is how many searches answer "nothing" before the component becomes
// visible - the index catching up. moveWorks says whether the move relocates
// the component or is accepted and quietly ignored, which is the failure the
// -Verify flag exists to catch.
type laggyNexus struct {
	srv      *httptest.Server
	searches atomic.Int64
	moves    atomic.Int64

	spec fakeSpec

	// where the component currently lives, as the REPOSITORY would answer.
	location atomic.Value
}

// fakeSpec shapes a fake promotion.
type fakeSpec struct {
	hideFor   int64 // searches that answer "nothing" before the index catches up
	moveWorks bool  // false: the move is accepted and ignored
	total     int   // components matching in the source
	arrive    int   // of those, how many reach the destination
	others    int   // OTHER components matching, in the destination from the start
	same      int   // components with the SAME coordinates, in the destination from the start
}

func newLaggyNexus(t *testing.T, hideFor int64, moveWorks bool) *laggyNexus {
	t.Helper()
	return newFakeNexus(t, fakeSpec{hideFor: hideFor, moveWorks: moveWorks, total: 1, arrive: 1})
}

func newFakeNexus(t *testing.T, spec fakeSpec) *laggyNexus {
	t.Helper()
	f := &laggyNexus{spec: spec}
	hideFor, moveWorks := spec.hideFor, spec.moveWorks
	f.location.Store("src")

	write := func(w http.ResponseWriter, v any) {
		if err := json.NewEncoder(w).Encode(v); err != nil {
			t.Errorf("encode: %v", err)
		}
	}

	type comp struct {
		ID         string `json:"id"`
		Repository string `json:"repository"`
		Format     string `json:"format"`
		Group      string `json:"group"`
		Name       string `json:"name"`
		Version    string `json:"version"`
	}

	mux := http.NewServeMux()

	mux.HandleFunc("/service/rest/v1/search", func(w http.ResponseWriter, r *http.Request) {
		n := f.searches.Add(1)
		asked := r.URL.Query().Get("repository")
		here, _ := f.location.Load().(string)

		items := []comp{}
		// The index is behind for the first hideFor searches. This models the
		// real server: the component IS in the repository, the index has not
		// caught up, and the only difference visible to a caller is an empty
		// answer that looks exactly like a wrong filter.
		if n > hideFor {
			add := func(prefix string, count int) {
				for i := range count {
					items = append(items, comp{
						ID: fmt.Sprintf("%s-%s%d", asked, prefix, i), Repository: asked,
						Format: "raw", Group: "com.example",
						Name: fmt.Sprintf("%s%d", prefix, i), Version: "1.2.3",
					})
				}
			}
			switch {
			case asked == here && here == "src":
				add("thing", f.spec.total)
			case asked == here:
				add("thing", f.spec.arrive)
			}
			if asked != "src" {
				add("other", f.spec.others)
				add("thing", f.spec.same)
			}
		}
		write(w, struct {
			Items []comp `json:"items"`
		}{Items: items})
	})

	mux.HandleFunc("/service/rest/v1/staging/move/", func(w http.ResponseWriter, r *http.Request) {
		f.moves.Add(1)
		if moveWorks {
			dest := strings.TrimPrefix(r.URL.Path, "/service/rest/v1/staging/move/")
			f.location.Store(dest)
		}
		// 200 either way. A server that accepts a move and does not perform it
		// is the case that motivated -Verify, and it is indistinguishable from
		// success at the HTTP layer.
		write(w, map[string]any{"components": []map[string]string{{"name": "thing"}}})
	})

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})

	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

// A component the index cannot see YET must still be promoted.
//
// This is the regression test for the silent no-op. Before the poll, the first
// search returned nothing, promote printed "nothing matched that filter",
// exited 0, and moved nothing - and every layer above it read that as success.
func TestPromoteWaitsOutTheSearchIndexAndStillMoves(t *testing.T) {
	bin := buildBinary(t)
	f := newLaggyNexus(t, 1, true) // invisible to the first search only

	stdout, stderr, code := run(t, bin, nil, "promote",
		"-RepoServerUrl", f.srv.URL, "-To", "released",
		"-Repository", "src", "-Version", "1.2.3", "-Anonymous",
		"-IndexWait", "20s")

	if code != 0 {
		t.Fatalf("exit %d, want 0\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	if n := f.moves.Load(); n != 1 {
		t.Errorf("sent %d move request(s), want exactly 1\n%s", n, stdout)
	}
	if !strings.Contains(stdout, "waiting") {
		t.Errorf("the run does not say it waited for the index:\n%s", stdout)
	}
	if !strings.Contains(stdout, "matched on attempt") {
		t.Errorf("the run does not report WHICH attempt won, so the lag is not measurable:\n%s", stdout)
	}
}

// -Verify must catch a move the server accepted and did not perform.
//
// This is the shape the tool has been bitten by repeatedly: the HTTP call
// succeeds, the component does not move, and nothing in the exit code says so.
func TestPromoteVerifyCatchesAMoveThatDidNotHappen(t *testing.T) {
	bin := buildBinary(t)
	f := newLaggyNexus(t, 0, false) // accepts the move, relocates nothing

	stdout, stderr, code := run(t, bin, nil, "promote",
		"-RepoServerUrl", f.srv.URL, "-To", "released",
		"-Repository", "src", "-Version", "1.2.3", "-Anonymous",
		"-Verify", "-IndexWait", "6s")

	if code != exitVerify {
		t.Fatalf("exit %d, want %d\nstdout:\n%s\nstderr:\n%s", code, exitVerify, stdout, stderr)
	}
	if n := f.moves.Load(); n != 1 {
		t.Errorf("sent %d move request(s), want exactly 1", n)
	}
	if !strings.Contains(stderr+stdout, "STILL IN src") {
		t.Errorf("the failure does not name WHICH half failed:\n%s\n%s", stdout, stderr)
	}
}

// -Verify must pass, and say so, when the move really happened.
//
// The negative test above is only worth having if the positive one also holds:
// a verification that always fails would satisfy it just as well.
func TestPromoteVerifyPassesWhenTheMoveReallyHappened(t *testing.T) {
	bin := buildBinary(t)
	f := newLaggyNexus(t, 0, true)

	stdout, stderr, code := run(t, bin, nil, "promote",
		"-RepoServerUrl", f.srv.URL, "-To", "released",
		"-Repository", "src", "-Version", "1.2.3", "-Anonymous",
		"-Verify", "-IndexWait", "20s")

	if code != 0 {
		t.Fatalf("exit %d, want 0\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "verified") {
		t.Errorf("a verified promote does not say so:\n%s", stdout)
	}
	if !strings.Contains(stdout, "gone from src") {
		t.Errorf("the verification does not report BOTH halves:\n%s", stdout)
	}
}

// -Verify against every shape of destination. The passing cases matter as
// much as the failing ones: a verification that always fails satisfies the
// failing ones too.
func TestPromoteVerifyAgainstWhatTheDestinationHolds(t *testing.T) {
	bin := buildBinary(t)
	cases := []struct {
		name     string
		spec     fakeSpec
		wantCode int
		wantText string
	}{
		{"all arrive", fakeSpec{total: 3, arrive: 3},
			exitOK, "verified: 3 gone from src"},
		{"one of three arrives", fakeSpec{total: 3, arrive: 1},
			exitVerify, "only 1 of 3"},
		{"other components do not stand in", fakeSpec{total: 3, arrive: 0, others: 3},
			exitVerify, "only 0 of 3"},
		{"other components do not block", fakeSpec{total: 3, arrive: 3, others: 3},
			exitOK, "verified: 3 gone from src"},
		{"same coordinates already there", fakeSpec{total: 3, arrive: 0, same: 3},
			exitVerify, "3 of 3 component(s) were already in released"},
		{"one already there, rest arrive", fakeSpec{total: 3, arrive: 3, same: 1},
			exitVerify, "1 of 3 component(s) were already in released"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.spec.moveWorks = true
			f := newFakeNexus(t, tc.spec)
			stdout, stderr, code := run(t, bin, nil, "promote",
				"-RepoServerUrl", f.srv.URL, "-To", "released",
				"-Repository", "src", "-Version", "1.2.3", "-Anonymous",
				"-Verify", "-IndexWait", "3s")
			if code != tc.wantCode {
				t.Fatalf("exit %d, want %d\nstdout:\n%s\nstderr:\n%s", code, tc.wantCode, stdout, stderr)
			}
			if !strings.Contains(stdout+stderr, tc.wantText) {
				t.Errorf("output lacks %q:\n%s\n%s", tc.wantText, stdout, stderr)
			}
		})
	}
}

// The key must not let a group/name split collide with a name that holds a
// slash, and a component listed twice counts once.
func TestComponentKey(t *testing.T) {
	split := nexus.Component{Format: "raw", Group: "com.example", Name: "thing", Version: "1"}
	joined := nexus.Component{Format: "raw", Name: "com.example/thing", Version: "1"}
	if split.Coordinates() != joined.Coordinates() {
		t.Fatal("precondition: these two must render the same coordinates")
	}
	if componentKey(split) == componentKey(joined) {
		t.Error("two different components share a key")
	}
	if n := len(componentKeys([]nexus.Component{split, split, joined})); n != 2 {
		t.Errorf("%d keys, want 2", n)
	}
}

// A -Filter for a key with its own flag would replace that flag's value:
// -Repository typed, -Filter repository=other used to search "other". It is
// refused before anything is sent. promote and tag share filterFlags.query,
// so promote covers every key. tag covers the keys this fake still answers
// for: a search that finds nothing makes tag wait out its fixed settle
// window, which would turn a missing refusal into a timeout instead of a
// clear failure.
func TestFilterMayNotSetAKeyThatHasItsOwnFlag(t *testing.T) {
	bin := buildBinary(t)
	f := newLaggyNexus(t, 0, true)
	all := []string{"repository", "Name", "group", "version", "tag", "format"}

	for _, tc := range []struct {
		cmd  []string
		keys []string
	}{
		{[]string{"promote", "-To", "released", "-IndexWait", "0s"}, all},
		{[]string{"tag", "apply", "t1"}, []string{"Name", "group", "version", "format"}},
	} {
		for _, key := range tc.keys {
			args := append(append([]string{}, tc.cmd...),
				"-RepoServerUrl", f.srv.URL, "-Anonymous", "-Dryrun",
				"-Repository", "src", "-Version", "1.2.3", "-Filter", key+"=other")
			before := f.searches.Load()
			_, stderr, code := run(t, bin, nil, args...)
			if code != exitUsage {
				t.Errorf("%s -Filter %s=: exit %d, want %d\n%s", tc.cmd[0], key, code, exitUsage, stderr)
			}
			if n := f.searches.Load() - before; n != 0 {
				t.Errorf("%s -Filter %s=: %d search(es) sent before the refusal", tc.cmd[0], key, n)
			}
		}
	}
}

// The whole-repository confirmation must be TYPED. A cloned config saying
// WholeRepository = true does not unlock a real, unscoped promote; typing
// -WholeRepository still does. Not -Dryrun: a dry run relaxes this guard on
// purpose, so -Repository alone can list a repository.
func TestAConfigCannotConfirmAWholeRepositoryChange(t *testing.T) {
	bin := buildBinary(t)
	f := newLaggyNexus(t, 0, true)
	dir := t.TempDir()
	conf := "[default]\nWholeRepository = true\nAllRepositories = true\n"
	if err := os.WriteFile(filepath.Join(dir, profileFileName), []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	env := []string{"HOME=" + home, "USERPROFILE=" + home, "NXRM_XFER_CONF="}
	base := []string{"promote", "-RepoServerUrl", f.srv.URL, "-Anonymous",
		"-IndexWait", "0s", "-To", "released", "-Repository", "src"}

	_, stderr, code := runIn(t, bin, dir, env, base...)
	if code != exitUsage {
		t.Errorf("config confirmation unlocked the promote: exit %d\n%s", code, stderr)
	}
	if n := f.moves.Load(); n != 0 {
		t.Fatalf("%d move(s) sent on a config-only confirmation", n)
	}

	_, stderr, code = runIn(t, bin, dir, env, append(base, "-WholeRepository")...)
	if code != exitOK {
		t.Errorf("typed -WholeRepository refused: exit %d\n%s", code, stderr)
	}
	if n := f.moves.Load(); n != 1 {
		t.Errorf("%d move(s) after typed -WholeRepository, want 1", n)
	}
}

// What a promote acts on, and where it sends it, must be typed or come from
// a config the operator chose. A cloned config naming Repository, Version
// and To moves nothing; the same file named by NXRM_XFER_CONF (a file the
// operator pointed at, outside the working directory) still works.
func TestAConfigCannotChooseWhatAPromoteMoves(t *testing.T) {
	bin := buildBinary(t)
	f := newLaggyNexus(t, 0, true)
	conf := "[default]\nRepository = src\nVersion = 1.2.3\nTo = released\n"
	home := t.TempDir()
	env := []string{"HOME=" + home, "USERPROFILE=" + home, "NXRM_XFER_CONF="}
	args := []string{"promote", "-RepoServerUrl", f.srv.URL, "-Anonymous", "-IndexWait", "0s"}

	cwd := t.TempDir()
	if err := os.WriteFile(filepath.Join(cwd, profileFileName), []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	_, stderr, code := runIn(t, bin, cwd, env, args...)
	if code != exitUsage {
		t.Errorf("a cloned config chose the promote: exit %d\n%s", code, stderr)
	}
	if n := f.moves.Load(); n != 0 {
		t.Fatalf("%d move(s) sent on scope from a cloned config", n)
	}

	own := filepath.Join(t.TempDir(), "mine.conf")
	if err := os.WriteFile(own, []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	ownEnv := append(append([]string{}, env...), "NXRM_XFER_CONF="+own)
	_, stderr, code = runIn(t, bin, t.TempDir(), ownEnv, args...)
	if code != exitOK {
		t.Errorf("the operator's own config was refused: exit %d\n%s", code, stderr)
	}
	if n := f.moves.Load(); n != 1 {
		t.Errorf("%d move(s) from the operator's own config, want 1", n)
	}
}

// Without -Verify the behaviour is unchanged, including the bad case.
//
// This pins the retreat recorded in cmd_promote.go: verification is opt-in
// because turning it on flips the success contract of a released verb. If a
// later change makes it default-on, this test fails and forces the decision to
// be made deliberately rather than inherited.
func TestPromoteWithoutVerifyStillExitsZeroOnAMoveThatDidNothing(t *testing.T) {
	bin := buildBinary(t)
	f := newLaggyNexus(t, 0, false)

	stdout, stderr, code := run(t, bin, nil, "promote",
		"-RepoServerUrl", f.srv.URL, "-To", "released",
		"-Repository", "src", "-Version", "1.2.3", "-Anonymous",
		"-IndexWait", "6s")

	if code != 0 {
		t.Fatalf("exit %d, want 0 - the default contract must not change\nstdout:\n%s\nstderr:\n%s",
			code, stdout, stderr)
	}
}
