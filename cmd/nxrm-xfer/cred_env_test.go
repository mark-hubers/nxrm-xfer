package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// The environment supplies the PASSWORD when -UserName names a plain account
// and -Password is absent.
//
// # WHY THIS IS NOT ALREADY COVERED
//
// TestUserNameFlagBeatsTheEnvironment passes -UserName AND -Password together,
// so it pins "a complete flag credential beats a complete environment one".
// That rule is deliberate and this test does not disturb it: here there is no
// -Password to win with, and the run failed outright with
//
//	no password given for "flag-user"
//
// while NEXUS_PASSWORD sat in the environment holding the answer. The docs
// promise an OR - README and the -AiHelp text both say "password from
// -Password or NEXUS_PASSWORD" - and the code implemented an AND, because the
// environment was only consulted when -UserName was ALSO unset.
//
// The half that matters for scripts: nxrm-xfer-run and CI put the password in
// the environment on purpose, so it never reaches a command line or a ps
// listing. Naming the account on the command line should not force the secret
// onto it too.
func TestEnvPasswordFillsInForAPlainAccountFlag(t *testing.T) {
	bin := buildBinary(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "flag-user" || pass != "env-pw" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/service/rest/v1/repositories" {
			if err := json.NewEncoder(w).Encode([]map[string]string{
				{"name": "r", "format": "raw", "type": "hosted"},
			}); err != nil {
				t.Errorf("encoding: %v", err)
			}
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	stdout, stderr, code := run(t, bin,
		[]string{"NEXUS_PASSWORD=env-pw"},
		"whoami", "-RepoServerUrl", srv.URL,
		"-UserName", "flag-user")

	if code != 0 {
		t.Fatalf("the environment password did not fill in for -UserName: exit %d\n%s\n%s",
			code, stdout, stderr)
	}
}

// The reference half of this guard is NOT tested here, deliberately.
//
// The obvious end-to-end version - run whoami with -UserName op://... and
// assert the refusal message is absent - reaches the REAL op CLI, because
// nothing between the flag and 1Password is faked at that level. Written and
// run once: it hung for thirty seconds waiting on a 1Password prompt, and a
// prompt is a window appearing outside Mark's five degrees of vision. A test
// that can do that is not slow, it is harmful.
//
// The behaviour is covered where it can be covered without a vault:
//
//	internal/secret/isreference_test.go   the prefix list, which is the part
//	                                      that can drift out of sync
//	internal/secret/resolve_test.go:89    the refusal itself, already pinned

// NXRM_XFER_USER / NXRM_XFER_PASSWORD, read as a pair ahead of NEXUS_*.
//
// # WHY A PAIR
//
// Other Nexus tools read NEXUS_PASSWORD too, so a machine can have one
// exported for something else. If each name fell back on its own,
// NXRM_XFER_USER plus that stray NEXUS_PASSWORD would send the wrong secret
// for the right account - and the server would only ever see a 401, never
// the reason. So if either NXRM_XFER_* name is set, NEXUS_* is not read.
func TestToolEnvCredentialPair(t *testing.T) {
	bin := buildBinary(t)

	// whoAmI accepts exactly one account and password and records every
	// password it was offered, so a test can prove a secret was NEVER sent.
	type seen struct {
		mu  sync.Mutex
		pws []string
	}
	whoAmI := func(user, pw string, got *seen) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			u, p, ok := r.BasicAuth()
			if ok {
				got.mu.Lock()
				got.pws = append(got.pws, p)
				got.mu.Unlock()
			}
			if !ok || u != user || p != pw {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if r.URL.Path == "/service/rest/v1/repositories" {
				if err := json.NewEncoder(w).Encode([]map[string]string{
					{"name": "r", "format": "raw", "type": "hosted"},
				}); err != nil {
					t.Errorf("encoding: %v", err)
				}
				return
			}
			http.NotFound(w, r)
		}))
	}

	t.Run("the new pair authenticates on its own", func(t *testing.T) {
		var got seen
		srv := whoAmI("tool-user", "tool-pw", &got)
		defer srv.Close()
		stdout, stderr, code := run(t, bin,
			[]string{"NXRM_XFER_USER=tool-user", "NXRM_XFER_PASSWORD=tool-pw",
				"NEXUS_USER=", "NEXUS_PASSWORD="},
			"whoami", "-RepoServerUrl", srv.URL)
		if code != exitOK {
			t.Fatalf("NXRM_XFER_USER/PASSWORD did not authenticate: exit %d\n%s\n%s",
				code, stdout, stderr)
		}
	})

	t.Run("the new pair beats NEXUS_*", func(t *testing.T) {
		var got seen
		srv := whoAmI("tool-user", "tool-pw", &got)
		defer srv.Close()
		stdout, stderr, code := run(t, bin,
			[]string{"NXRM_XFER_USER=tool-user", "NXRM_XFER_PASSWORD=tool-pw",
				"NEXUS_USER=old-user", "NEXUS_PASSWORD=old-pw"},
			"whoami", "-RepoServerUrl", srv.URL)
		if code != exitOK {
			t.Fatalf("NEXUS_* won over NXRM_XFER_*: exit %d\n%s\n%s", code, stdout, stderr)
		}
	})

	t.Run("NEXUS_* still works when the new pair is unset", func(t *testing.T) {
		var got seen
		srv := whoAmI("old-user", "old-pw", &got)
		defer srv.Close()
		stdout, stderr, code := run(t, bin,
			[]string{"NEXUS_USER=old-user", "NEXUS_PASSWORD=old-pw"},
			"whoami", "-RepoServerUrl", srv.URL)
		if code != exitOK {
			t.Fatalf("the NEXUS_* fallback broke: exit %d\n%s\n%s", code, stdout, stderr)
		}
	})

	t.Run("a stray NEXUS_PASSWORD is never paired with NXRM_XFER_USER", func(t *testing.T) {
		var got seen
		srv := whoAmI("tool-user", "stray-pw", &got)
		defer srv.Close()
		_, stderr, code := run(t, bin,
			[]string{"NXRM_XFER_USER=tool-user", "NEXUS_PASSWORD=stray-pw", "NEXUS_USER="},
			"whoami", "-RepoServerUrl", srv.URL)
		if code != exitAuth {
			t.Fatalf("exit %d, want %d (no password)\n%s", code, exitAuth, stderr)
		}
		if !strings.Contains(stderr, "no password given") {
			t.Errorf("the refusal must say the password is missing: %q", stderr)
		}
		got.mu.Lock()
		defer got.mu.Unlock()
		for _, p := range got.pws {
			if p == "stray-pw" {
				t.Fatal("NEXUS_PASSWORD was sent beside NXRM_XFER_USER")
			}
		}
	})

	// A server entry's saved UserName fills in only when the environment
	// names no account. Before NXRM_XFER_USER existed that check read
	// NEXUS_USER alone, so the entry would have taken over the account
	// while the password still came from NXRM_XFER_PASSWORD.
	serverConf := func(t *testing.T, url string) string {
		conf := filepath.Join(t.TempDir(), "conf")
		content := "[server s]\nUrl = " + url + "\nUserName = entry-user\n"
		if err := os.WriteFile(conf, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return conf
	}

	t.Run("NXRM_XFER_USER beats a server entry's UserName", func(t *testing.T) {
		var got seen
		srv := whoAmI("tool-user", "tool-pw", &got)
		defer srv.Close()
		stdout, stderr, code := run(t, bin,
			[]string{"NXRM_XFER_CONF=" + serverConf(t, srv.URL), "NXRM_XFER_SERVER=",
				"NXRM_XFER_USER=tool-user", "NXRM_XFER_PASSWORD=tool-pw",
				"NEXUS_USER=", "NEXUS_PASSWORD="},
			"whoami", "-Server", "s")
		if code != exitOK {
			t.Fatalf("the server entry's UserName won over NXRM_XFER_USER: exit %d\n%s\n%s",
				code, stdout, stderr)
		}
	})

	t.Run("NXRM_XFER_PASSWORD alone pairs with the server entry's UserName", func(t *testing.T) {
		var got seen
		srv := whoAmI("entry-user", "tool-pw", &got)
		defer srv.Close()
		stdout, stderr, code := run(t, bin,
			[]string{"NXRM_XFER_CONF=" + serverConf(t, srv.URL), "NXRM_XFER_SERVER=",
				"NXRM_XFER_PASSWORD=tool-pw", "NEXUS_USER=", "NEXUS_PASSWORD="},
			"whoami", "-Server", "s")
		if code != exitOK {
			t.Fatalf("the entry's account did not take NXRM_XFER_PASSWORD: exit %d\n%s\n%s",
				code, stdout, stderr)
		}
	})
}
