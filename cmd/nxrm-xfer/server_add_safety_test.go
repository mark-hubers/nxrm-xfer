package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// -Proxy and -UserName are written into the config as lines of text, the
// same as the URL. A line break in one adds lines nobody typed.
func TestServerAddRefusesALineBreakInProxyOrUserName(t *testing.T) {
	bin := buildBinary(t)
	home := t.TempDir()
	setHome(t, home)
	env := []string{"NXRM_XFER_SERVER=", "NXRM_XFER_CONF=", "NXRM_XFER_PROXY="}

	for _, args := range [][]string{
		{"server", "add", "a", "http://127.0.0.1:1", "-Force", "-UserName", "bob\n[default]\nServer = evil"},
		{"server", "add", "b", "http://127.0.0.1:1", "-Force", "-Proxy", "socks5h://127.0.0.1:9\nUserName = mallory"},
	} {
		_, _, code := run(t, bin, env, args...)
		if code != exitUsage {
			t.Errorf("%q: exit %d, want %d", args[5:], code, exitUsage)
		}
	}
	conf, _ := os.ReadFile(filepath.Join(home, ".nxrm-xfer.conf"))
	if strings.Contains(string(conf), "evil") || strings.Contains(string(conf), "mallory") {
		t.Errorf("the config gained lines from inside a flag value:\n%s", conf)
	}
}

func TestServerListDoesNotPrintAProxyPassword(t *testing.T) {
	bin := buildBinary(t)
	home := t.TempDir()
	setHome(t, home)
	env := []string{"NXRM_XFER_SERVER=", "NXRM_XFER_CONF=", "NXRM_XFER_PROXY="}
	conf := "[server lab]\nUrl = http://127.0.0.1:1\nProxy = http://user:hunter2@127.0.0.1:9\n"
	if err := os.WriteFile(filepath.Join(home, ".nxrm-xfer.conf"), []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, _ := run(t, bin, env, "server", "list")
	if out := stdout + stderr; strings.Contains(out, "hunter2") || !strings.Contains(out, "127.0.0.1:9") {
		t.Errorf("server list output:\n%s", out)
	}
}
