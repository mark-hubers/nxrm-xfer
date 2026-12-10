package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestBuildScriptRefusesBadArguments pins the arguments build-nxrm-xfer must
// turn away BEFORE it builds anything. Each of these used to build a binary
// and exit 0:
//
//   - --version with nothing after it fell back to the git stamp in silence
//   - --version --all took "--all" as the version and built one platform
//   - a version with a space in it reached the linker as extra settings, so
//     "9.9 -X main.defaultServer=http://x" built that server into the binary
//   - an UPDATE_PREFIX with no leading slash ran the repository name and the
//     path together: "raw-hosted" + "tools/x" printed as "raw-hostedtools/x"
//
// Every case exits before a build, so the test leaves nothing behind.
func TestBuildScriptRefusesBadArguments(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("build-nxrm-xfer is a bash script")
	}
	noSlash := filepath.Join(t.TempDir(), "noslash.env")
	if err := os.WriteFile(noSlash, []byte("UPDATE_REPO=raw-hosted\nUPDATE_PREFIX=tools/x\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		args []string
		want string
	}{
		{"version with no value", []string{"--version"}, "--version needs a value"},
		{"version swallowing the next option", []string{"--version", "--all"}, "--version needs a value"},
		{"version carrying a second linker setting", []string{"--version", "9.9 -X main.defaultServer=http://x"}, "version may only contain"},
		{"update prefix with no leading slash", []string{"--org", noSlash}, "UPDATE_PREFIX must start with /"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out, err := exec.Command("bash", append([]string{"../../build-nxrm-xfer"}, c.args...)...).CombinedOutput()
			code := 0
			if exit, ok := err.(*exec.ExitError); ok {
				code = exit.ExitCode()
			} else if err != nil {
				t.Fatal(err)
			}
			if code != 2 {
				t.Errorf("exit %d, want 2\n%s", code, out)
			}
			if strings.Contains(string(out), "-PASS-") {
				t.Errorf("it built something before refusing:\n%s", out)
				_ = os.Remove("nxrm-xfer")
			}
			if !strings.Contains(string(out), c.want) {
				t.Errorf("the refusal does not say %q:\n%s", c.want, out)
			}
		})
	}
}

// TestBuiltInUpdatePrefixIsNormalised covers the same slash from the Go
// side: a build made with a raw -ldflags line never passes through the
// script's check, and must not join the two names either.
func TestBuiltInUpdatePrefixIsNormalised(t *testing.T) {
	t.Setenv("NXRM_XFER_UPDATE_REPO", "")
	t.Setenv("NXRM_XFER_UPDATE_PREFIX", "")
	oldRepo, oldPrefix := defaultUpdateRepo, defaultUpdatePrefix
	defer func() { defaultUpdateRepo, defaultUpdatePrefix = oldRepo, oldPrefix }()

	defaultUpdateRepo, defaultUpdatePrefix = "raw-hosted", "tools/x"
	if got := defaultUpdateSource().Prefix; got != "/tools/x" {
		t.Errorf("prefix = %q, want %q", got, "/tools/x")
	}

	defaultUpdateRepo, defaultUpdatePrefix = "", ""
	if got := defaultUpdateSource().Prefix; got != "" {
		t.Errorf("an unset prefix became %q, want it left empty", got)
	}
}
