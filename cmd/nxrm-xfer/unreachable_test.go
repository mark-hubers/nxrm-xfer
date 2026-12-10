package main

import (
	"net"
	"strings"
	"testing"
	"time"

	"github.com/mark-hubers/nxrm-xfer/internal/fakesocks"
)

// A server that cannot be reached must say so, say what to check, and not
// spend a minute finding out. Measured before this: a host that dropped
// packets kept -SelfUpdate silent for over six minutes.
func TestAnUnreachableServerFailsFastAndSaysWhy(t *testing.T) {
	bin := buildBinary(t)
	// Nothing from the machine running the tests. Through its proxy the name
	// is looked up by the proxy and the failure is a different one; its
	// NO_PROXY can send the proxy cases straight to the server; a NEXUS_USER
	// without a password fails before any network is tried.
	setHome(t, t.TempDir())
	noProxy := []string{"HTTP_PROXY=", "HTTPS_PROXY=", "ALL_PROXY=", "NO_PROXY=",
		"http_proxy=", "https_proxy=", "all_proxy=", "no_proxy=",
		"NXRM_XFER_PROXY=", "NXRM_XFER_CONF=", "NEXUS_USER=", "NEXUS_PASSWORD="}

	// A name that does not exist: no retry can change that answer, so the
	// default four attempts must not run. .invalid is reserved (RFC 6761).
	// The default schedule waits about 50s, so 15s separates the two and
	// leaves room for a slow resolver.
	start := time.Now()
	_, stderr, code := run(t, bin, noProxy, "whoami",
		"-RepoServerUrl", "https://nexus.nxrm-xfer-test.invalid")
	if took := time.Since(start); took > 15*time.Second {
		t.Errorf("a host that does not exist took %v; the retry schedule ran", took.Round(time.Second))
	}
	if code == 0 || !strings.Contains(stderr, "cannot find host nexus.nxrm-xfer-test.invalid") ||
		!strings.Contains(stderr, "Check that name") {
		t.Errorf("exit %d, stderr:\n%s\nwant the host named and what to check", code, stderr)
	}

	// A port that refuses: retried, and the retry is visible without -Debug1.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	_, stderr, code = run(t, bin, noProxy, "whoami",
		"-RepoServerUrl", "http://"+addr, "-Retry", "2", "-RetryWait", "1s")
	for _, want := range []string{
		"-WARN-   " + addr + " refused the connection, trying again",
		"(attempt 2 of 2)",
		"Off the work network?",
	} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr lacks %q:\n%s", want, stderr)
		}
	}
	if code == 0 {
		t.Error("exit 0 for a server that never answered")
	}

	// -Quiet drops the progress line, never the error.
	_, stderr, _ = run(t, bin, noProxy, "whoami", "-Quiet",
		"-RepoServerUrl", "http://"+addr, "-Retry", "2", "-RetryWait", "1s")
	if strings.Contains(stderr, "-WARN-") || !strings.Contains(stderr, "-ERROR-") {
		t.Errorf("-Quiet stderr:\n%s\nwant the error and no retry line", stderr)
	}

	// A dead proxy: the address that did not answer is the PROXY's. Missed
	// at first, because net/http wraps the dial inside "proxyconnect".
	for _, scheme := range []string{"http", "socks5h"} {
		_, stderr, _ = run(t, bin, noProxy, "whoami",
			"-RepoServerUrl", "https://nexus.example.com", "-Proxy", scheme+"://"+addr,
			"-Retry", "2", "-RetryWait", "1s")
		if !strings.Contains(stderr, "-WARN-   "+addr+" refused the connection") ||
			!strings.Contains(stderr, "check that it is running") {
			t.Errorf("dead %s proxy, stderr:\n%s\nwant the proxy named", scheme, stderr)
		}
	}

	// A tunnel that is up but whose far end cannot reach Nexus: two tries,
	// not the three asked for. NoReply because that is what ssh -D does,
	// measured through a real one.
	socks := fakesocks.Failing(t, fakesocks.NoReply)
	_, stderr, code = run(t, bin, noProxy, "whoami",
		"-RepoServerUrl", "https://nexus.example.com", "-Proxy", "socks5h://"+socks,
		"-Retry", "3", "-RetryWait", "1s")
	for _, want := range []string{
		"-WARN-   the proxy at " + socks + " could not reach nexus.example.com:443 (it closed the connection)",
		"(attempt 2 of 2)",
		"The proxy is up.",
	} {
		if !strings.Contains(stderr, want) {
			t.Errorf("tunnel that cannot get through, stderr lacks %q:\n%s", want, stderr)
		}
	}
	if code == 0 {
		t.Error("exit 0 through a tunnel that could not get through")
	}
}

// Workers share the client, so many files failing at once must not print
// many lines.
func TestRetryNoticeIsAtMostOneLineEveryTenSeconds(t *testing.T) {
	var out strings.Builder
	now := time.Unix(1_000_000, 0)
	notice := retryNotice(&out, func() time.Time { return now })

	notice("no answer from 10.0.0.1:443", 5*time.Second, 2, 4)
	notice("no answer from 10.0.0.1:443", 5*time.Second, 2, 4)
	now = now.Add(9 * time.Second)
	notice("no answer from 10.0.0.1:443", 15*time.Second, 3, 4)
	if n := strings.Count(out.String(), "-WARN-"); n != 1 {
		t.Fatalf("%d lines inside ten seconds, want 1:\n%s", n, out.String())
	}
	now = now.Add(time.Second)
	notice("no answer from 10.0.0.1:443", 15*time.Second, 3, 4)
	if n := strings.Count(out.String(), "-WARN-"); n != 2 {
		t.Fatalf("%d lines after ten seconds, want 2:\n%s", n, out.String())
	}
	if !strings.Contains(out.String(), "trying again in 5s (attempt 2 of 4)") {
		t.Errorf("line does not say the wait and attempt:\n%s", out.String())
	}
}
