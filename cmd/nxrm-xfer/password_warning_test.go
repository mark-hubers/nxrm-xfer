package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// -Password WARNS, and four documents used to claim it could not be used.
//
// README.md, HOWTO.md, the -h usage and the -AiHelp briefing all said "the
// password never goes on the command line" while main.go accepted -Password
// in silence. The -AiHelp one is the dangerous one: it is a MACHINE contract,
// and an agent could design a pipeline around a guarantee the code never made.
//
// An external review caught it on 2026-08-29 by reading the flag definition
// next to the sentence. Nothing in the suite would have.
//
// The warning is what makes those sentences true, so it is pinned here. The
// flag is deliberately NOT refused: a refusal breaks pipelines already using
// it, and this is a transfer tool -- somebody is mid-run right now.
func TestPasswordOnTheCommandLineWarns(t *testing.T) {
	bin := buildBinary(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "u" || pass != "p" {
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

	_, stderr, code := run(t, bin, nil,
		"whoami", "-RepoServerUrl", srv.URL, "-UserName", "u", "-Password", "p")

	// It must still WORK. A warning that breaks the run is a refusal wearing
	// a warning's clothes, and refusing was the option deliberately not taken.
	if code != exitOK {
		t.Fatalf("-Password must still work, got exit %d: %s", code, stderr)
	}
	if !strings.Contains(stderr, "-WARNING-") || !strings.Contains(stderr, "-Password") {
		t.Errorf("-Password did not warn. The docs say it does, and a doc that\n"+
			"promises a warning nobody emits is the bug this test exists for.\n"+
			"stderr was:\n%s", stderr)
	}
}

// The quiet paths must NOT warn, or the warning becomes noise and gets
// ignored -- which is the same as not warning at all.
func TestTheSafeCredentialFormsDoNotWarn(t *testing.T) {
	bin := buildBinary(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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

	for _, tc := range []struct {
		name string
		env  []string
		args []string
	}{
		{"environment", []string{"NEXUS_USER=u", "NEXUS_PASSWORD=p"}, nil},
		{"anonymous", nil, []string{"-Anonymous"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := append([]string{"whoami", "-RepoServerUrl", srv.URL}, tc.args...)
			_, stderr, _ := run(t, bin, tc.env, args...)
			if strings.Contains(stderr, "-Password puts the secret") {
				t.Errorf("%s warned about -Password when none was given:\n%s", tc.name, stderr)
			}
		})
	}
}
