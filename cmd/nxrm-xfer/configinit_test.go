package main

import (
	"flag"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The starter config must CHANGE NOTHING. Every SETTING is commented, so a
// file appearing in a home directory cannot alter how the next run behaves -
// the one property that makes writing it uninvited acceptable at all.
func TestEverySettingInTheStarterConfigIsCommented(t *testing.T) {
	for i, line := range strings.Split(starterConfig, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		// The section header is live by design: [default] is what applies
		// when no -Profile is given. It carries no keys, so it still
		// changes nothing.
		if trimmed == "[default]" {
			continue
		}
		t.Errorf("line %d is live configuration, not a comment: %q", i+1, trimmed)
	}
}

// It must survive the parser it is written for. A starter file that the tool
// itself refuses is worse than none.
func TestTheStarterConfigParses(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, profileFileName)
	if err := os.WriteFile(path, []byte(starterConfig), 0o600); err != nil {
		t.Fatalf("writing: %v", err)
	}
	secs, err := parseProfiles(path)
	if err != nil {
		t.Fatalf("the starter config does not parse: %v", err)
	}
	if len(secs["default"]) != 0 {
		t.Errorf("[default] carries live keys: %v", secs["default"])
	}
}

// NEVER IN CI. An ephemeral runner does not benefit from a file it throws
// away, and several jobs can share one home directory.
func TestNoConfigIsWrittenInCI(t *testing.T) {
	for _, envVar := range []string{"GITHUB_ACTIONS", "CI", "JENKINS_URL"} {
		t.Run(envVar, func(t *testing.T) {
			home := t.TempDir()
			setHome(t, home)
			t.Setenv("NXRM_XFER_CONF", "")
			for _, k := range []string{"GITHUB_ACTIONS", "CI", "JENKINS_URL"} {
				t.Setenv(k, "")
			}
			if envVar == "GITHUB_ACTIONS" {
				t.Setenv(envVar, "true")
			} else {
				t.Setenv(envVar, "yes")
			}

			ensureStarterConfig()

			if _, err := os.Stat(filepath.Join(home, profileFileName)); err == nil {
				t.Errorf("%s was set and a config was written anyway", envVar)
			}
		})
	}
}

// Under `go test` stdin is not a terminal, so this also covers the TTY guard:
// no person present, no file. It is the same path a cron job takes.
func TestNoConfigIsWrittenWithoutATerminal(t *testing.T) {
	// Pin the branch. Calling through to the real personPresent made this
	// pass in a shell with no controlling terminal and fail when go test was
	// run from a real one.
	old := presentCheck
	presentCheck = func() bool { return false }
	t.Cleanup(func() { presentCheck = old })

	home := t.TempDir()
	setHome(t, home)
	t.Setenv("NXRM_XFER_CONF", "")
	for _, k := range []string{"GITHUB_ACTIONS", "CI", "JENKINS_URL"} {
		t.Setenv(k, "")
	}

	ensureStarterConfig()

	if _, err := os.Stat(filepath.Join(home, profileFileName)); err == nil {
		t.Error("a config was written with no terminal attached")
	}
}

// AN EXISTING FILE IS NEVER TOUCHED. Overwriting settings somebody typed,
// because the overwrite is "only defaults", is the worst failure available
// here - it is silent and it destroys work.
func TestAnExistingConfigIsNeverOverwritten(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, profileFileName)
	mine := "[default]\nConcurrency = 8\n"
	if err := os.WriteFile(path, []byte(mine), 0o600); err != nil {
		t.Fatalf("writing: %v", err)
	}
	setHome(t, home)
	t.Setenv("NXRM_XFER_CONF", path)

	ensureStarterConfig()

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading back: %v", err)
	}
	if string(got) != mine {
		t.Error("an existing config was overwritten")
	}
}

// The file names the Agent key, which is the whole reason for writing it.
// Somebody who never reads -h should still find the feature.
func TestTheStarterConfigExplainsAgent(t *testing.T) {
	for _, want := range []string{"Agent", "NXRM_XFER_AGENT", "Password"} {
		if !strings.Contains(starterConfig, want) {
			t.Errorf("the starter config never mentions %q", want)
		}
	}
}

// THE MIRROR. Without this, the "write it" branch had no deterministic
// coverage at all - every existing test asserted the file was NOT written,
// so deleting the write entirely would have kept the suite green.
func TestAConfigIsWrittenWhenAPersonIsPresent(t *testing.T) {
	old := presentCheck
	presentCheck = func() bool { return true }
	t.Cleanup(func() { presentCheck = old })

	home := t.TempDir()
	setHome(t, home)
	t.Setenv("NXRM_XFER_CONF", "")
	for _, k := range []string{"GITHUB_ACTIONS", "CI", "JENKINS_URL"} {
		t.Setenv(k, "")
	}

	ensureStarterConfig()

	path := filepath.Join(home, profileFileName)
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("no config was written for a present person: %v", err)
	}
	if string(body) != starterConfig {
		t.Error("what was written is not the starter config")
	}
	// 0600: it is about to hold somebody's settings, and the parser refuses
	// passwords precisely because people try to put them here anyway.
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	// Windows has no Unix permission bits: Go reports any writable file as
	// 0666 there, so the mode is only meaningful elsewhere.
	if perm := info.Mode().Perm(); runtime.GOOS != "windows" && perm != 0o600 {
		t.Errorf("permissions are %v, want 0600", perm)
	}
}

// An edited config must take effect with no -Profile. applyProfile used to
// return immediately when no profile was named, so [default] was inert.
func TestAnEditedDefaultSectionApplies(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, profileFileName)
	body := strings.Replace(starterConfig, "# Agent =", "Agent = coral-nightly", 1)
	if body == starterConfig {
		t.Fatal("the starter config no longer carries a commented Agent key")
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("writing: %v", err)
	}
	t.Setenv("NXRM_XFER_CONF", path)

	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	var c commonFlags
	addCommon(fs, &c)
	if err := fs.Parse(nil); err != nil {
		t.Fatalf("parse: %v", err)
	}
	if err := applyProfile(fs, ""); err != nil {
		t.Fatalf("applyProfile: %v", err)
	}
	if c.agent != "coral-nightly" {
		t.Errorf("Agent from [default] did not apply: %q", c.agent)
	}
}
