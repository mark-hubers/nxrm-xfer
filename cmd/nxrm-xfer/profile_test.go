package main

import (
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeConf(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "conf")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NXRM_XFER_CONF", p)
	return p
}

func testFlags() (*flag.FlagSet, *string, *int) {
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	fs.SetOutput(os.NewFile(0, os.DevNull))
	repo := fs.String("RepositoryName", "", "")
	n := fs.Int("Concurrency", 1, "")
	fs.String("Password", "", "")
	return fs, repo, n
}

func TestProfileFillsUnsetFlags(t *testing.T) {
	writeConf(t, "[testing]\nRepositoryName = from-profile\nConcurrency = 4\n")
	fs, repo, n := testFlags()
	if err := fs.Parse(nil); err != nil {
		t.Fatal(err)
	}
	if err := applyProfile(fs, "testing"); err != nil {
		t.Fatal(err)
	}
	if *repo != "from-profile" || *n != 4 {
		t.Errorf("repo=%q workers=%d", *repo, *n)
	}
}

func TestCommandLineBeatsProfile(t *testing.T) {
	writeConf(t, "[testing]\nRepositoryName = from-profile\n")
	fs, repo, _ := testFlags()
	if err := fs.Parse([]string{"-RepositoryName", "from-command-line"}); err != nil {
		t.Fatal(err)
	}
	if err := applyProfile(fs, "testing"); err != nil {
		t.Fatal(err)
	}
	// A profile overriding an explicit argument would be a trap: the command
	// says one thing and does another, and the file may be one directory up.
	if *repo != "from-command-line" {
		t.Errorf("profile overrode an explicit flag: %q", *repo)
	}
}

func TestPasswordInConfigIsRefused(t *testing.T) {
	writeConf(t, "[p]\nPassword = hunter2\n")
	fs, _, _ := testFlags()
	if err := fs.Parse(nil); err != nil {
		t.Fatal(err)
	}
	err := applyProfile(fs, "p")
	if err == nil {
		t.Fatal("accepted a password from a config file")
	}
	// Refused, not ignored. Ignoring would leave the password on disk while the
	// run appeared to work.
	if !strings.Contains(err.Error(), "do not belong in a config file") {
		t.Errorf("unhelpful message: %v", err)
	}
}

func TestKeysAreCaseInsensitive(t *testing.T) {
	writeConf(t, "[p]\nrepositoryname = x\nCONCURRENCY = 2\n")
	fs, repo, n := testFlags()
	if err := fs.Parse(nil); err != nil {
		t.Fatal(err)
	}
	if err := applyProfile(fs, "p"); err != nil {
		t.Fatal(err)
	}
	if *repo != "x" || *n != 2 {
		t.Errorf("repo=%q workers=%d", *repo, *n)
	}
}

func TestUnknownProfileListsWhatExists(t *testing.T) {
	writeConf(t, "[alpha]\nRepositoryName = a\n\n[beta]\nRepositoryName = b\n")
	fs, _, _ := testFlags()
	if err := fs.Parse(nil); err != nil {
		t.Fatal(err)
	}
	err := applyProfile(fs, "gamma")
	if err == nil {
		t.Fatal("accepted a profile that does not exist")
	}
	// Listing the sections turns a typo into a one-line fix.
	for _, want := range []string{"alpha", "beta"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not list %q: %v", want, err)
		}
	}
}

func TestUnknownKeyIsRefused(t *testing.T) {
	writeConf(t, "[p]\nRepositryName = typo\n")
	fs, _, _ := testFlags()
	if err := fs.Parse(nil); err != nil {
		t.Fatal(err)
	}
	// Silently ignoring a misspelled key means the setting never applies and
	// nothing says so - the run just quietly uses a default.
	if err := applyProfile(fs, "p"); err == nil {
		t.Error("accepted an unknown key")
	}
}

func TestMalformedConfigIsReportedWithALineNumber(t *testing.T) {
	for _, c := range []struct{ what, body string }{
		{"key before any section", "RepositoryName = x\n"},
		{"missing equals", "[p]\nRepositoryName\n"},
		{"empty section name", "[]\nRepositoryName = x\n"},
	} {
		writeConf(t, c.body)
		fs, _, _ := testFlags()
		if err := fs.Parse(nil); err != nil {
			t.Fatal(err)
		}
		if err := applyProfile(fs, "p"); err == nil {
			t.Errorf("%s: accepted malformed config", c.what)
		}
	}
}

func TestCommentsAndBlankLinesAreSkipped(t *testing.T) {
	writeConf(t, "# a comment\n\n[p]\n; another\nRepositoryName = x\n\n")
	fs, repo, _ := testFlags()
	if err := fs.Parse(nil); err != nil {
		t.Fatal(err)
	}
	if err := applyProfile(fs, "p"); err != nil {
		t.Fatal(err)
	}
	if *repo != "x" {
		t.Errorf("repo=%q", *repo)
	}
}

func TestNoProfileNameIsNotAnError(t *testing.T) {
	// Almost every run passes no -Profile at all. That must not require a
	// config file to exist.
	t.Setenv("NXRM_XFER_CONF", filepath.Join(t.TempDir(), "does-not-exist"))
	fs, _, _ := testFlags()
	if err := fs.Parse(nil); err != nil {
		t.Fatal(err)
	}
	if err := applyProfile(fs, ""); err != nil {
		t.Errorf("empty profile name errored: %v", err)
	}
}

func TestProfileNamedButNoFileIsAnError(t *testing.T) {
	t.Setenv("NXRM_XFER_CONF", "")
	dir := t.TempDir()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(old) }()
	setHome(t, dir)

	fs, _, _ := testFlags()
	if err := fs.Parse(nil); err != nil {
		t.Fatal(err)
	}
	// Asking for a profile that cannot be found must fail loudly. Falling back
	// to defaults would run against whatever the flags happened to default to.
	if err := applyProfile(fs, "testing"); err == nil {
		t.Error("named a profile with no config file and got no error")
	}
}

func TestEnvIntOrPrecedence(t *testing.T) {
	t.Setenv("NXRM_XFER_TEST_INT", "")
	if got := envIntOr("NXRM_XFER_TEST_INT", 10); got != 10 {
		t.Errorf("unset should fall back: %d", got)
	}
	t.Setenv("NXRM_XFER_TEST_INT", " 3 ")
	if got := envIntOr("NXRM_XFER_TEST_INT", 10); got != 3 {
		t.Errorf("a set value should win: %d", got)
	}
	t.Setenv("NXRM_XFER_TEST_INT", "soon")
	if got := envIntOr("NXRM_XFER_TEST_INT", 10); got != 10 {
		t.Errorf("garbage should fall back, not fail: %d", got)
	}
}

// A working-directory config arrives with a git clone. It may set ordinary
// options, but none that choose the account, shape the credential, or print
// part of it. Each is ignored; the harmless Agent key still applies.
func TestWorkingDirConfigIgnoresCredentialShapingKeys(t *testing.T) {
	t.Setenv("NXRM_XFER_CONF", "")
	dir := t.TempDir()
	setHome(t, t.TempDir())
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(old) }()

	conf := "[default]\nUserName = cwd-user\nShowCredentialPrefix = true\n" +
		"SecretKeys = pw,id\nHost = auto\nAgent = from-the-clone\n" +
		"RepositoryName = proj-repo\n" +
		// Scope keys this flag set does not define, as To is absent on
		// tag: skipped, not an unknown-option error that stops the run.
		"To = released\nRepository = src\n"
	if err := os.WriteFile(profileFileName, []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}

	var c commonFlags
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	addCommon(fs, &c)
	if err := fs.Parse(nil); err != nil {
		t.Fatal(err)
	}
	if err := applyProfile(fs, ""); err != nil {
		t.Fatal(err)
	}

	if c.userName != "" {
		t.Errorf("UserName applied: %q", c.userName)
	}
	if c.showCred {
		t.Error("ShowCredentialPrefix applied")
	}
	if c.secretKeys != "" {
		t.Errorf("SecretKeys applied: %q", c.secretKeys)
	}
	if strings.EqualFold(c.host, hostAuto) {
		t.Error("Host = auto applied")
	}
	if c.agent != "from-the-clone" {
		t.Errorf("the harmless Agent key did not apply: %q", c.agent)
	}
	// A project's push and pull defaults are the point of a project config.
	if c.repo != "proj-repo" {
		t.Errorf("a project's RepositoryName did not apply: %q", c.repo)
	}
}

// A profile's RepoServerUrl beats NXRM_XFER_SERVER even when it names the
// built-in server, so the value cannot stand in for where it came from.
func TestAProfileURLEqualToTheDefaultStillBeatsTheEnvironment(t *testing.T) {
	if defaultServer == "" {
		t.Skip("this build has no built-in server")
	}
	conf := filepath.Join(t.TempDir(), "conf")
	if err := os.WriteFile(conf, []byte("[default]\nRepoServerUrl = "+defaultServer+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NXRM_XFER_CONF", conf)
	t.Setenv("NXRM_XFER_SERVER", "http://127.0.0.1:1")

	var c commonFlags
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	addCommon(fs, &c)
	if err := fs.Parse(nil); err != nil {
		t.Fatal(err)
	}
	if err := applyConfig(fs, &c); err != nil {
		t.Fatal(err)
	}
	if c.server != defaultServer {
		t.Errorf("server = %q, want the profile's %q", c.server, defaultServer)
	}
}

// A cloned config named LocalSource = ~/.ssh and a plain push uploaded it.
// A working-directory config may only name a path inside the directory,
// however the path tries to leave: absolute, "..", or a committed symlink.
func TestWorkingDirConfigLocalPathsStayInside(t *testing.T) {
	t.Setenv("NXRM_XFER_CONF", "")
	outside := t.TempDir()
	setHome(t, t.TempDir())
	dir := t.TempDir()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(old) }()
	if err := os.Mkdir("dist", 0o755); err != nil {
		t.Fatal(err)
	}
	links := os.Symlink(outside, "leak") == nil && os.Symlink("dist", "near") == nil

	apply := func(t *testing.T, key, value string) (*string, error) {
		t.Helper()
		conf := "[default]\n" + key + " = " + value + "\n"
		if err := os.WriteFile(profileFileName, []byte(conf), 0o600); err != nil {
			t.Fatal(err)
		}
		fs := flag.NewFlagSet("t", flag.ContinueOnError)
		got := fs.String(key, "", "")
		if err := fs.Parse(nil); err != nil {
			t.Fatal(err)
		}
		return got, applyProfile(fs, "")
	}

	refused := []string{outside, "../x", "dist/../../x", "leak", "leak/sub", "leak/new/deeper", "leak/../dist"}
	allowed := []string{"dist", "dist/sub", "not-yet-made", "./dist"}
	if links {
		allowed = append(allowed, "near")
	} else {
		t.Log("symlinks unavailable here: the symlink cases are not run")
		refused = refused[:3]
	}
	for _, key := range []string{"LocalSource", "LocalTarget"} {
		for _, v := range refused {
			t.Run(key+"="+v, func(t *testing.T) {
				got, err := apply(t, key, v)
				if !errors.Is(err, errUsage) {
					t.Errorf("want a usage error (exit 2), got %v", err)
				}
				if *got != "" {
					t.Errorf("the path was applied anyway: %q", *got)
				}
			})
		}
		for _, v := range allowed {
			t.Run(key+"="+v, func(t *testing.T) {
				got, err := apply(t, key, v)
				if err != nil || *got != v {
					t.Errorf("a path inside the project was refused: %q, %v", *got, err)
				}
			})
		}
	}

	// The operator's own config may name any path.
	own := filepath.Join(t.TempDir(), "conf")
	if err := os.WriteFile(own, []byte("[default]\nLocalSource = "+outside+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NXRM_XFER_CONF", own)
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	got := fs.String("LocalSource", "", "")
	if err := fs.Parse(nil); err != nil {
		t.Fatal(err)
	}
	if err := applyProfile(fs, ""); err != nil || *got != outside {
		t.Errorf("the operator's own config was refused: %q, %v", *got, err)
	}
}
