package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// push LOCAL REPO/PATH: from, then to. The same idea as pull REPO/PATH LOCAL.
func TestPushShortForm(t *testing.T) {
	dir := t.TempDir()
	for _, c := range []struct {
		name       string
		pos        []string
		repo, path string
		wantErr    bool
	}{
		{"local, then repository and folder", []string{dir, "repo/team/test"}, "repo", "team/test", false},
		{"backslashes, as typed on Windows", []string{dir, `repo\team\test`}, "repo", "team/test", false},
		{"a trailing slash changes nothing", []string{dir, "repo/team/test/"}, "repo", "team/test", false},
		{"the repository alone is its top folder", []string{dir, "repo"}, "repo", "", false},
		{"one word is not enough", []string{dir}, "", "", true},
		{"swapped: the first word must be on this machine", []string{"repo/team/test", dir}, "", "", true},
		{"no repository before the slash", []string{dir, "/team/test"}, "", "", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			local, repo, path, err := pushShortForm(c.pos)
			if c.wantErr {
				if !errors.Is(err, errUsage) {
					t.Fatalf("got local=%q repo=%q path=%q err=%v, want a usage error", local, repo, path, err)
				}
				return
			}
			if err != nil || local != dir || repo != c.repo || path != c.path {
				t.Errorf("got local=%q repo=%q path=%q err=%v, want %q %q %q", local, repo, path, err, dir, c.repo, c.path)
			}
		})
	}
}

// Through the binary. A request reaching the server proves the short form
// was accepted; a refusal must come before anything is sent.
func TestBinaryPushShortForm(t *testing.T) {
	bin := buildBinary(t)
	setHome(t, t.TempDir())
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "one.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	var hits atomic.Int64
	var mu sync.Mutex
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		mu.Lock()
		asked = append(asked, r.URL.Path)
		mu.Unlock()
		http.NotFound(w, r)
	}))
	defer srv.Close()
	env := []string{"NXRM_XFER_SERVER=" + srv.URL, "NXRM_XFER_CONF=", "NXRM_XFER_PROXY=",
		"NXRM_XFER_USER=someone", "NXRM_XFER_PASSWORD=not-a-real-password",
		"NEXUS_USER=", "NEXUS_PASSWORD=", "NO_PROXY=127.0.0.1", "HTTPS_PROXY=", "HTTP_PROXY="}

	_, stderr, code := run(t, bin, env, "push", dir, "myrepo/team/test", "-Dryrun")
	mu.Lock()
	first := strings.Join(asked, " ")
	mu.Unlock()
	if code == exitUsage || !strings.Contains(first, "/repositories/myrepo") {
		t.Errorf("short form: exit %d, asked %q, want a lookup of repository myrepo\n%s", code, first, stderr)
	}

	for _, args := range [][]string{
		{"push", "myrepo/team/test", dir},
		{"push", dir},
		{"push", dir, "myrepo/team/test", "-RepositoryName", "other"},
		{"push", dir, "myrepo/team/test", "-RepositoryPath", "elsewhere"},
		{"push", dir, "myrepo/team/test", "-LocalSource", filepath.Join(dir, "one.txt")},
	} {
		before := hits.Load()
		_, _, code := run(t, bin, env, args...)
		if code != exitUsage || hits.Load() != before {
			t.Errorf("%q: exit %d and %d request(s) sent, want exit %d and none",
				args[1:], code, hits.Load()-before, exitUsage)
		}
	}
}

func TestCommandHelpLeadsWithHowToCallIt(t *testing.T) {
	bin := buildBinary(t)
	for cmd, want := range map[string]string{
		"push": "push LOCAL REPO/PATH",
		"pull": "pull REPO/PATH [LOCAL]",
		"find": "find REPO/PATH",
	} {
		stdout, stderr, _ := run(t, bin, nil, cmd, "-h")
		out := stdout + stderr
		i, j := strings.Index(out, want), strings.Index(out, "-Agent")
		if i < 0 || j < 0 || i > j {
			t.Errorf("%s -h: %q should come before the flag list (found at %d, flags at %d)", cmd, want, i, j)
		}
	}
}
