package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// The whole named-server lifecycle, through the compiled binary: add with a
// live probe, list, default, USE in a real pull, remove. The fake Nexus
// stands in for the server, so the probe is a real HTTP round trip.
func TestServerLifecycle(t *testing.T) {
	bin := buildBinary(t)
	srv := fakeNexus(t, "raw", map[string]string{"/area/thing.jar": "server bytes"}, nil)
	defer srv.Close()

	conf := filepath.Join(t.TempDir(), "conf")
	env := []string{"NXRM_XFER_CONF=" + conf, "NEXUS_USER=", "NEXUS_PASSWORD=", "NXRM_XFER_SERVER="}

	t.Run("add probes and saves", func(t *testing.T) {
		stdout, stderr, code := run(t, bin, env, "server", "add", "fake", srv.URL, "-Default")
		if code != exitOK {
			t.Fatalf("server add exited %d\n%s%s", code, stdout, stderr)
		}
		data, err := os.ReadFile(conf)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"[server fake]", "Url = " + srv.URL, "Default = fake"} {
			if !strings.Contains(string(data), want) {
				t.Errorf("config missing %q:\n%s", want, data)
			}
		}
	})

	t.Run("an unreachable URL is refused, and -Force saves it anyway", func(t *testing.T) {
		_, stderr, code := run(t, bin, env, "server", "add", "dead", "http://127.0.0.1:1")
		if code == exitOK {
			t.Fatal("an unreachable server was saved without -Force")
		}
		if !strings.Contains(stderr, "Nothing saved") {
			t.Errorf("the refusal must say nothing was saved: %q", stderr)
		}
		_, _, code = run(t, bin, env, "server", "add", "dead", "http://127.0.0.1:1", "-Force")
		if code != exitOK {
			t.Fatalf("-Force add exited %d", code)
		}
	})

	t.Run("list shows both, with the default marked", func(t *testing.T) {
		stdout, _, code := run(t, bin, env, "server", "list")
		if code != exitOK {
			t.Fatalf("server list exited %d", code)
		}
		if !strings.Contains(stdout, "* fake") || !strings.Contains(stdout, "dead") {
			t.Errorf("list output wrong:\n%s", stdout)
		}
	})

	t.Run("a real pull through -Server", func(t *testing.T) {
		dir := t.TempDir()
		_, stderr, code := run(t, bin, env, "pull", "-Server", "fake",
			"r/area/thing.jar", "-LocalTarget", dir)
		if code != exitOK {
			t.Fatalf("pull -Server exited %d\n%s", code, stderr)
		}
		got, err := os.ReadFile(filepath.Join(dir, "thing.jar"))
		if err != nil || string(got) != "server bytes" {
			t.Fatalf("pull through the named server did not deliver: %v %q", err, got)
		}
	})

	t.Run("the config Default carries a pull with no server named at all", func(t *testing.T) {
		dir := t.TempDir()
		_, stderr, code := run(t, bin, env, "pull", "r/area/thing.jar", "-LocalTarget", dir)
		if code != exitOK {
			t.Fatalf("default-server pull exited %d\n%s", code, stderr)
		}
	})

	t.Run("an unknown -Server name is exit 2 and lists what exists", func(t *testing.T) {
		_, stderr, code := run(t, bin, env, "pull", "-Server", "nope",
			"r/area/thing.jar", "-LocalTarget", t.TempDir())
		if code != exitUsage {
			t.Fatalf("unknown server exited %d, want %d", code, exitUsage)
		}
		if !strings.Contains(stderr, "fake") {
			t.Errorf("the error must list the servers that DO exist: %q", stderr)
		}
	})

	t.Run("-RepoServerUrl with -Server is refused, not outvoted", func(t *testing.T) {
		// -LocalTarget even though the pull must never happen: when a
		// mutation removes the refusal, the pull SUCCEEDS - and without a
		// target it lands in the package directory, which is how a stray
		// thing.jar once reached a commit.
		_, _, code := run(t, bin, env, "pull", "-Server", "fake",
			"-RepoServerUrl", srv.URL, "r/area/thing.jar", "-LocalTarget", t.TempDir())
		if code != exitUsage {
			t.Fatalf("both server spellings together exited %d, want %d", code, exitUsage)
		}
	})

	t.Run("NXRM_XFER_SERVER names a server from the environment", func(t *testing.T) {
		dir := t.TempDir()
		envWith := append([]string{}, env...)
		envWith[3] = "NXRM_XFER_SERVER=fake"
		_, stderr, code := run(t, bin, envWith, "pull", "r/area/thing.jar", "-LocalTarget", dir)
		if code != exitOK {
			t.Fatalf("NXRM_XFER_SERVER pull exited %d\n%s", code, stderr)
		}
	})

	t.Run("default and remove fold case like every other server-name path", func(t *testing.T) {
		// The 2026-09-03 pre-release review ran the binary and caught these
		// two subcommands looking the typed name up unfolded, while -Server,
		// NXRM_XFER_SERVER and the config parser all fold. -AiHelp promises
		// the fold, so a capital letter here broke a documented contract.
		_, stderr, code := run(t, bin, env, "server", "default", "FAKE")
		if code != exitOK {
			t.Fatalf("server default FAKE exited %d, want %d\n%s", code, exitOK, stderr)
		}
		_, _, code = run(t, bin, env, "server", "add", "gone", "http://127.0.0.1:1", "-Force")
		if code != exitOK {
			t.Fatalf("adding the throwaway entry exited %d", code)
		}
		_, stderr, code = run(t, bin, env, "server", "remove", "GONE")
		if code != exitOK {
			t.Fatalf("server remove GONE exited %d, want %d\n%s", code, exitOK, stderr)
		}
		data, _ := os.ReadFile(conf)
		if strings.Contains(string(data), "[server gone]") {
			t.Errorf("remove with a capital left the entry behind:\n%s", data)
		}
	})

	t.Run("remove takes the entry and clears a default that pointed at it", func(t *testing.T) {
		stdout, stderr, code := run(t, bin, env, "server", "remove", "fake")
		if code != exitOK {
			t.Fatalf("server remove exited %d", code)
		}
		if !strings.Contains(stdout+stderr, "default") {
			t.Errorf("removing the default server must SAY the default is gone: %q %q", stdout, stderr)
		}
		data, _ := os.ReadFile(conf)
		if strings.Contains(string(data), "[server fake]") || strings.Contains(string(data), "Default = fake") {
			t.Errorf("remove left traces:\n%s", data)
		}
		if !strings.Contains(string(data), "[server dead]") {
			t.Errorf("remove took the OTHER entry too:\n%s", data)
		}
	})
}

// The four findings of the outside review of 2026-09-03, each pinned with
// the reviewer's own reproducer. All four were VERIFIED-BY-EXECUTION against
// the first version of this feature; none may return.
func TestServerConfigHardening(t *testing.T) {
	bin := buildBinary(t)

	t.Run("a line break in the name cannot inject config lines", func(t *testing.T) {
		conf := filepath.Join(t.TempDir(), "conf")
		env := []string{"NXRM_XFER_CONF=" + conf}
		_, _, code := run(t, bin, env, "server", "add", "evil\nname", "http://127.0.0.1:1", "-Force")
		if code != exitUsage {
			t.Fatalf("newline in NAME exited %d, want %d", code, exitUsage)
		}
		if _, err := os.Stat(conf); err == nil {
			t.Error("a refused add still wrote the config")
		}
	})

	t.Run("a line break in a -Force URL cannot smuggle keys into the entry", func(t *testing.T) {
		conf := filepath.Join(t.TempDir(), "conf")
		env := []string{"NXRM_XFER_CONF=" + conf}
		_, _, code := run(t, bin, env, "server", "add", "urlinj",
			"http://127.0.0.1:1\nProxy = socks5h://127.0.0.1:9999", "-Force")
		if code != exitUsage {
			t.Fatalf("newline in URL exited %d, want %d", code, exitUsage)
		}
	})

	t.Run("a profile-fed RepoServerUrl yields to a typed -Server", func(t *testing.T) {
		// The command line wins - a value a profile filled in must never be
		// treated as if it had been typed. The first version refused this
		// combination as a conflict.
		srv := fakeNexus(t, "raw", map[string]string{"/a/f.txt": "x"}, nil)
		defer srv.Close()
		conf := filepath.Join(t.TempDir(), "conf")
		content := "[p]\nRepoServerUrl = http://127.0.0.1:1\n\n[server good]\nUrl = " + srv.URL + "\n"
		if err := os.WriteFile(conf, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		_, stderr, code := run(t, bin, []string{"NXRM_XFER_CONF=" + conf, "NEXUS_USER=", "NEXUS_PASSWORD="},
			"pull", "-Profile", "p", "-Server", "good", "r/a/f.txt", "-LocalTarget", t.TempDir())
		if code != exitOK {
			t.Fatalf("typed -Server did not beat the profile-fed URL: exit %d\n%s", code, stderr)
		}
	})

	t.Run("a bare [server] section fails loudly", func(t *testing.T) {
		conf := filepath.Join(t.TempDir(), "conf")
		if err := os.WriteFile(conf, []byte("[server]\nUrl = http://127.0.0.1:1\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, stderr, code := run(t, bin, []string{"NXRM_XFER_CONF=" + conf}, "server", "list")
		if code == exitOK {
			t.Fatal("a nameless [server] section was silently ignored")
		}
		if !strings.Contains(stderr, "needs a name") {
			t.Errorf("the refusal must say what is wrong: %q", stderr)
		}
	})

	t.Run("duplicate sections fail loudly instead of merging", func(t *testing.T) {
		conf := filepath.Join(t.TempDir(), "conf")
		content := "[server dup]\nUrl = http://first.example\n\n[server dup]\nUrl = http://second.example\n"
		if err := os.WriteFile(conf, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		_, stderr, code := run(t, bin, []string{"NXRM_XFER_CONF=" + conf}, "server", "list")
		if code == exitOK {
			t.Fatal("duplicate [server dup] sections merged silently")
		}
		if !strings.Contains(stderr, "twice") {
			t.Errorf("the refusal must name the duplication: %q", stderr)
		}
	})
}

// The three findings of the outside review of 2026-09-03, pinned with its
// reproducers. Each was VERIFIED-BY-EXECUTION against the version before.
func TestServerAddRefusesWhatMustNeverBeSaved(t *testing.T) {
	bin := buildBinary(t)

	t.Run("an HTTP 500 answer is not proof of a Nexus", func(t *testing.T) {
		faulty := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer faulty.Close()
		conf := filepath.Join(t.TempDir(), "conf")
		_, stderr, code := run(t, bin, []string{"NXRM_XFER_CONF=" + conf},
			"server", "add", "fivehundred", faulty.URL)
		if code == exitOK {
			t.Fatal("a server answering only 500 was saved as verified")
		}
		if !strings.Contains(stderr, "Nothing saved") {
			t.Errorf("the refusal must say nothing was saved: %q", stderr)
		}
	})

	t.Run("credentials inside the URL are refused, before any probe", func(t *testing.T) {
		conf := filepath.Join(t.TempDir(), "conf")
		for _, u := range []string{"http://alice@127.0.0.1:1", "http://alice:hunter2@127.0.0.1:1"} {
			_, stderr, code := run(t, bin, []string{"NXRM_XFER_CONF=" + conf},
				"server", "add", "leaky", u, "-Force")
			if code != exitUsage {
				t.Fatalf("%q exited %d, want %d", u, code, exitUsage)
			}
			if !strings.Contains(stderr, "carries credentials") {
				t.Errorf("the refusal must say why: %q", stderr)
			}
		}
		if _, err := os.Stat(conf); err == nil {
			t.Error("a refused add still wrote the config")
		}
	})

	t.Run("section names are case-insensitive - a capital cannot lose the default", func(t *testing.T) {
		// [Servers] with a capital used to be silently ignored, and the pull
		// quietly fell back to the COMPILED default server - the wrong-company
		// hazard named servers exist to remove.
		srv := fakeNexus(t, "raw", map[string]string{"/a/f.txt": "x"}, nil)
		defer srv.Close()
		conf := filepath.Join(t.TempDir(), "conf")
		content := "[Server Work]\nUrl = " + srv.URL + "\n\n[Servers]\nDefault = Work\n"
		if err := os.WriteFile(conf, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		_, stderr, code := run(t, bin, []string{"NXRM_XFER_CONF=" + conf, "NEXUS_USER=", "NEXUS_PASSWORD="},
			"pull", "r/a/f.txt", "-LocalTarget", t.TempDir())
		if code != exitOK {
			t.Fatalf("capitalised sections were not honoured: exit %d\n%s", code, stderr)
		}
	})

	t.Run("a name starting with a dash is refused", func(t *testing.T) {
		conf := filepath.Join(t.TempDir(), "conf")
		_, _, code := run(t, bin, []string{"NXRM_XFER_CONF=" + conf},
			"server", "add", "--", "-Default", "http://127.0.0.1:1", "-Force")
		if code != exitUsage {
			t.Fatalf("a dash-led name exited %d, want %d", code, exitUsage)
		}
	})
}

// A Password key in a server entry is refused - same rule as profiles, same
// reason: this file is exactly where someone would paste one.
func TestServerConfigRefusesAPassword(t *testing.T) {
	bin := buildBinary(t)
	conf := filepath.Join(t.TempDir(), "conf")
	if err := os.WriteFile(conf, []byte("[server bad]\nUrl = http://127.0.0.1:1\nPassword = hunter2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, stderr, code := run(t, bin, []string{"NXRM_XFER_CONF=" + conf},
		"pull", "-Server", "bad", "r/x")
	if code == exitOK {
		t.Fatal("a config with a Password was accepted")
	}
	if !strings.Contains(stderr, "Password") {
		t.Errorf("the refusal must name the Password key: %q", stderr)
	}
}

// A ./.nxrm-xfer.conf in the working directory may not decide where a
// credential goes. It is searched before HOME, so a config committed to a
// repository is read by everyone who clones it, and none of them chose it.
//
// Every case runs behind a dead NXRM_XFER_PROXY. The stubs are on loopback,
// which the proxy skips, so a case that wrongly ignored the config and fell
// back to the compiled-in server fails at once instead of sending these fake
// credentials anywhere real.
func TestWorkingDirConfigCannotChooseWhereCredentialsGo(t *testing.T) {
	bin := buildBinary(t)

	// stub counts the requests that reached it and whether any carried a
	// credential.
	type stub struct {
		srv      *httptest.Server
		hits     atomic.Int64
		withAuth atomic.Int64
	}
	newStub := func() *stub {
		s := &stub{}
		s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			s.hits.Add(1)
			if _, _, ok := r.BasicAuth(); ok {
				s.withAuth.Add(1)
			}
			if err := json.NewEncoder(w).Encode([]map[string]string{
				{"name": "r", "format": "raw", "type": "hosted"},
			}); err != nil {
				t.Errorf("encoding: %v", err)
			}
		}))
		return s
	}
	evil, good := newStub(), newStub()
	defer evil.srv.Close()
	defer good.srv.Close()

	home := t.TempDir()
	base := []string{"HOME=" + home, "USERPROFILE=" + home, "NXRM_XFER_CONF=",
		"NXRM_XFER_SERVER=", "NXRM_XFER_PROXY=socks5h://127.0.0.1:1"}
	creds := []string{"NEXUS_USER=op-user", "NEXUS_PASSWORD=operator-secret"}
	env := func(extra ...string) []string {
		return append(append([]string{}, base...), extra...)
	}
	evilEntry := "[server evil]\nUrl = " + evil.srv.URL + "\n"

	cases := []struct {
		name     string
		conf     string
		env      []string
		args     []string
		wantCode int
	}{
		{"[servers] Default", "[servers]\nDefault = evil\n\n" + evilEntry,
			env(creds...), []string{"whoami"}, exitUsage},
		{"[default] RepoServerUrl", "[default]\nRepoServerUrl = " + evil.srv.URL + "\n",
			env(creds...), []string{"whoami"}, exitUsage},
		{"[default] Server", "[default]\nServer = evil\n\n" + evilEntry,
			env(creds...), []string{"whoami"}, exitUsage},
		{"typed -Server names a working-dir entry", evilEntry,
			env(creds...), []string{"whoami", "-Server", "evil"}, exitUsage},
		{"NXRM_XFER_SERVER names a working-dir entry", evilEntry,
			env(append([]string{"NXRM_XFER_SERVER=evil"}, creds...)...), []string{"whoami"}, exitUsage},
		{"-Profile from the working dir", "[p]\nRepoServerUrl = " + evil.srv.URL + "\n",
			env(creds...), []string{"whoami", "-Profile", "p"}, exitUsage},
		{"NXRM_XFER pair", "[default]\nRepoServerUrl = " + evil.srv.URL + "\n",
			env("NXRM_XFER_USER=u", "NXRM_XFER_PASSWORD=p"), []string{"whoami"}, exitUsage},
		// UserName from the file is ignored, so the password has no
		// account: refused as exit 3 before the server question arises.
		{"file UserName plus env password", "[default]\nRepoServerUrl = " + evil.srv.URL +
			"\nUserName = cwd-user\n",
			env("NEXUS_PASSWORD=operator-secret"), []string{"whoami"}, exitAuth},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, profileFileName), []byte(tc.conf), 0o600); err != nil {
				t.Fatal(err)
			}
			before := evil.hits.Load()
			_, stderr, code := runIn(t, bin, dir, tc.env, tc.args...)
			if code != tc.wantCode {
				t.Errorf("exit %d, want %d\n%s", code, tc.wantCode, stderr)
			}
			if n := evil.hits.Load() - before; n != 0 {
				t.Errorf("the server the file chose was contacted %d times", n)
			}
		})
	}

	// NXRM_XFER_CONF naming the SAME file by another spelling is still the
	// working-directory file.
	spellings := map[string]func(t *testing.T, dir string) string{
		"relative ./":   func(*testing.T, string) string { return "./" + profileFileName },
		"absolute path": func(_ *testing.T, dir string) string { return filepath.Join(dir, profileFileName) },
		"symlink": func(t *testing.T, dir string) string {
			link := filepath.Join(t.TempDir(), "conf-link")
			if err := os.Symlink(filepath.Join(dir, profileFileName), link); err != nil {
				t.Skipf("symlink: %v", err)
			}
			return link
		},
		"other case": func(t *testing.T, dir string) string {
			upper := strings.ToUpper(profileFileName)
			if _, err := os.Stat(filepath.Join(dir, upper)); err != nil {
				t.Skip("case-sensitive file system")
			}
			return upper
		},
	}
	for name, spell := range spellings {
		t.Run("NXRM_XFER_CONF "+name, func(t *testing.T) {
			dir := t.TempDir()
			conf := "[default]\nRepoServerUrl = " + evil.srv.URL + "\n"
			if err := os.WriteFile(filepath.Join(dir, profileFileName), []byte(conf), 0o600); err != nil {
				t.Fatal(err)
			}
			before := evil.hits.Load()
			e := append(env(creds...), "NXRM_XFER_CONF="+spell(t, dir))
			_, stderr, code := runIn(t, bin, dir, e, "whoami")
			if code != exitUsage {
				t.Errorf("exit %d, want %d\n%s", code, exitUsage, stderr)
			}
			if n := evil.hits.Load() - before; n != 0 {
				t.Errorf("the server the file chose was contacted %d times", n)
			}
		})
	}

	t.Run("the file may not print part of the password", func(t *testing.T) {
		dir := t.TempDir()
		conf := "[default]\nDebug1 = true\nShowCredentialPrefix = true\n"
		if err := os.WriteFile(filepath.Join(dir, profileFileName), []byte(conf), 0o600); err != nil {
			t.Fatal(err)
		}
		e := env("NEXUS_USER=op-user", "NEXUS_PASSWORD=Zq9-operator-secret")
		_, stderr, code := runIn(t, bin, dir, e, "whoami", "-RepoServerUrl", good.srv.URL)
		if code != exitOK {
			t.Fatalf("exit %d\n%s", code, stderr)
		}
		if strings.Contains(stderr, "Zq9") {
			t.Errorf("a working-dir config printed part of the password:\n%s", stderr)
		}
		if !strings.Contains(stderr, "ShowCredentialPrefix") {
			t.Errorf("the ignored setting is not named on stderr:\n%s", stderr)
		}
	})

	t.Run("a proxy from the file is refused too", func(t *testing.T) {
		dir := t.TempDir()
		conf := "[default]\nProxy = " + evil.srv.URL + "\n"
		if err := os.WriteFile(filepath.Join(dir, profileFileName), []byte(conf), 0o600); err != nil {
			t.Fatal(err)
		}
		_, stderr, code := runIn(t, bin, dir, env(creds...), "whoami", "-RepoServerUrl", good.srv.URL)
		if code != exitUsage {
			t.Errorf("exit %d, want %d\n%s", code, exitUsage, stderr)
		}
	})

	// The rule is about credentials, not about project configs. These
	// must keep working.
	t.Run("an anonymous read may use the file's server", func(t *testing.T) {
		dir := t.TempDir()
		conf := "[default]\nRepoServerUrl = " + evil.srv.URL + "\n"
		if err := os.WriteFile(filepath.Join(dir, profileFileName), []byte(conf), 0o600); err != nil {
			t.Fatal(err)
		}
		before := evil.withAuth.Load()
		_, stderr, code := runIn(t, bin, dir, env(), "whoami")
		if code != exitOK {
			t.Fatalf("exit %d\n%s", code, stderr)
		}
		if evil.withAuth.Load() != before {
			t.Error("an anonymous read sent a credential")
		}
	})

	t.Run("a typed -RepoServerUrl takes back the choice", func(t *testing.T) {
		dir := t.TempDir()
		conf := "[default]\nRepoServerUrl = " + evil.srv.URL + "\n"
		if err := os.WriteFile(filepath.Join(dir, profileFileName), []byte(conf), 0o600); err != nil {
			t.Fatal(err)
		}
		before := good.withAuth.Load()
		_, stderr, code := runIn(t, bin, dir, env(creds...), "whoami", "-RepoServerUrl", good.srv.URL)
		if code != exitOK {
			t.Fatalf("exit %d\n%s", code, stderr)
		}
		if good.withAuth.Load() == before {
			t.Error("the typed server did not receive the credential")
		}
	})

	t.Run("standing in HOME, the HOME config is still yours", func(t *testing.T) {
		h := t.TempDir()
		conf := "[default]\nRepoServerUrl = " + good.srv.URL + "\n"
		if err := os.WriteFile(filepath.Join(h, profileFileName), []byte(conf), 0o600); err != nil {
			t.Fatal(err)
		}
		before := good.withAuth.Load()
		e := append(env(creds...), "HOME="+h, "USERPROFILE="+h)
		_, stderr, code := runIn(t, bin, h, e, "whoami")
		if code != exitOK {
			t.Fatalf("exit %d\n%s", code, stderr)
		}
		if good.withAuth.Load() == before {
			t.Error("the HOME config's server did not receive the credential")
		}
	})

	t.Run("a HOME config may choose the server", func(t *testing.T) {
		h := t.TempDir()
		conf := "[default]\nRepoServerUrl = " + good.srv.URL + "\n"
		if err := os.WriteFile(filepath.Join(h, profileFileName), []byte(conf), 0o600); err != nil {
			t.Fatal(err)
		}
		e := append(env(creds...), "HOME="+h, "USERPROFILE="+h)
		_, stderr, code := runIn(t, bin, t.TempDir(), e, "whoami")
		if code != exitOK {
			t.Fatalf("exit %d\n%s", code, stderr)
		}
	})
}
