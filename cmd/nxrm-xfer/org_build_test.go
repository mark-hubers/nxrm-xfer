package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

// TestUpdateWithNoSourceIsRefusedBeforeAnyRequest pins what a plain build
// does when asked to update: it has no built-in source, so it must say so
// and exit as a usage error. The server named here is a closed port, so a
// run that got as far as connecting would fail differently and slowly.
func TestUpdateWithNoSourceIsRefusedBeforeAnyRequest(t *testing.T) {
	if defaultUpdateRepo != "" {
		t.Skip("this build has a built-in update source")
	}
	bin := buildBinary(t)
	setHome(t, t.TempDir())
	t.Setenv("NXRM_XFER_UPDATE_REPO", "")
	t.Setenv("NXRM_XFER_UPDATE_PREFIX", "")
	stdout, stderr, code := run(t, bin, []string{"NXRM_XFER_SERVER=http://127.0.0.1:1"}, "-CheckUpdate")
	if code != exitUsage {
		t.Errorf("exit %d, want %d (usage)\nstdout: %s\nstderr: %s", code, exitUsage, stdout, stderr)
	}
	if !strings.Contains(stdout+stderr, "no built-in update source") {
		t.Errorf("the refusal does not say why:\nstdout: %s\nstderr: %s", stdout, stderr)
	}
}

// TestOrgBuildCarriesEveryValue guards the one silent failure in
// `build-nxrm-xfer --org`: the Go linker ignores a -X that names a variable
// that does not exist. Rename a variable in orgdefaults.go, forget the
// script, and an organisation's build quietly becomes a plain build with no
// server in it - and nothing says so.
//
// So this reads the variable names out of the script itself, builds once
// with a distinct marker in each, and looks for every marker in the binary.
// A name the linker did not recognise leaves no marker behind.
func TestOrgBuildCarriesEveryValue(t *testing.T) {
	script, err := os.ReadFile("../../build-nxrm-xfer")
	if err != nil {
		t.Fatal(err)
	}
	// Every call site, wherever it sits in its case arm: UPDATE_PREFIX checks
	// its value first, so its org_set is not on the line that names the key.
	names := regexp.MustCompile(`org_set (\w+)\s+"\$val"`).FindAllStringSubmatch(string(script), -1)
	if len(names) < 7 {
		t.Fatalf("only %d org_set lines found in build-nxrm-xfer - the format moved", len(names))
	}

	var flags []string
	markers := map[string]string{}
	for i, n := range names {
		marker := fmt.Sprintf("orgmarker%02dqzx", i)
		markers[n[1]] = marker
		flags = append(flags, "-X main."+n[1]+"="+marker)
	}

	out := filepath.Join(t.TempDir(), "nxrm-org")
	if runtime.GOOS == "windows" {
		out += ".exe"
	}
	// -trimpath is load-bearing, not tidiness. Without it Go records the whole
	// -ldflags line in the binary's build info, so EVERY marker is in there
	// whether its variable exists or not, and this test can never fail. Found
	// by planting a wrong name: the first version of this test passed it.
	// build-nxrm-xfer builds with -trimpath too, so this is also the real shape.
	build := exec.Command("go", "build", "-trimpath", "-ldflags", strings.Join(flags, " "), "-o", out, ".")
	if msg, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, msg)
	}
	bin, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	for name, marker := range markers {
		if !bytes.Contains(bin, []byte(marker)) {
			t.Errorf("build-nxrm-xfer sets main.%s, but the binary does not carry it - "+
				"no such string variable in package main", name)
		}
	}
}
