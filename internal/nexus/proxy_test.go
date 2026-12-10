package nexus

import (
	"net/http"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

// The precedence, and the fallback that must not be disturbed.
func TestProxyPrecedence(t *testing.T) {
	req, _ := http.NewRequest(http.MethodGet, "https://nexus.internal/x", nil)

	t.Run("IPv6 NO_PROXY entries are honoured", func(t *testing.T) {
		// "[::1]" cut at the first colon made host "[" - the entry never
		// matched and the request WAS proxied despite NO_PROXY. Found by a
		// release review running the stdlib side by side on the same input.
		//
		// THE ADDRESS IS 2001:db8::1, NOT ::1, AND THAT MATTERS.
		//
		// This test used ::1 because it is the shortest IPv6 literal to type,
		// which quietly made it test two rules at once: IPv6 bracket parsing,
		// and whether a loopback address is proxied at all. Once loopback
		// became an unconditional bypass - which is what Go itself does, see
		// isLoopbackHost - the second half of this subtest could not pass, and
		// the failure read as a regression in NO_PROXY parsing rather than as
		// two rules sharing one fixture.
		//
		// 2001:db8::1 is the RFC 3849 documentation range. It exercises the
		// bracket parsing identically and is not loopback, so each rule is
		// pinned by the test that is actually about it.
		req6, _ := http.NewRequest(http.MethodGet, "https://[2001:db8::1]/x", nil)
		for _, entry := range []string{"[2001:db8::1]", "[2001:db8::1]:443", "2001:db8::1"} {
			t.Setenv(ProxyEnv, "socks5h://127.0.0.1:9080")
			// no_proxy FIRST: Windows environment names are case-insensitive,
			// so setting it AFTER NO_PROXY clobbered the entry there - this
			// exact test went red only on the Windows CI job.
			t.Setenv("no_proxy", "")
			t.Setenv("NO_PROXY", entry)
			fn, err := proxyFunc("", "", func(string) {})
			if err != nil {
				t.Fatal(err)
			}
			u, err := fn(req6)
			if err != nil || u != nil {
				t.Errorf("NO_PROXY=%q did not bypass the proxy for [2001:db8::1]: got %v", entry, u)
			}
		}
		// And an entry naming a DIFFERENT port must still proxy.
		t.Setenv("NO_PROXY", "[2001:db8::1]:8443")
		fn, err := proxyFunc("", "", func(string) {})
		if err != nil {
			t.Fatal(err)
		}
		if u, _ := fn(req6); u == nil {
			t.Error("NO_PROXY=[2001:db8::1]:8443 must NOT bypass a request on the default port")
		}
	})

	t.Run("a server config proxy is used when nothing else names one", func(t *testing.T) {
		t.Setenv(ProxyEnv, "")
		t.Setenv("NO_PROXY", "")
		t.Setenv("no_proxy", "")
		fn, err := proxyFunc("", "socks5h://127.0.0.1:7777", func(string) {})
		if err != nil {
			t.Fatal(err)
		}
		u, err := fn(req)
		if err != nil || u == nil || u.Host != "127.0.0.1:7777" {
			t.Fatalf("server config proxy not used: %v %v", u, err)
		}
	})

	t.Run("the environment BEATS the server config proxy - Mark's rule", func(t *testing.T) {
		// The config says how the server is usually reached; the environment
		// says what the machine has RIGHT NOW. A tunnel opened on a different
		// port must win without editing any file.
		t.Setenv(ProxyEnv, "socks5h://127.0.0.1:11080")
		t.Setenv("NO_PROXY", "")
		t.Setenv("no_proxy", "")
		fn, err := proxyFunc("", "socks5h://127.0.0.1:7777", func(string) {})
		if err != nil {
			t.Fatal(err)
		}
		u, err := fn(req)
		if err != nil || u == nil || u.Host != "127.0.0.1:11080" {
			t.Fatalf("env did not beat the server config proxy: %v %v", u, err)
		}
	})

	t.Run("-Proxy beats both", func(t *testing.T) {
		t.Setenv(ProxyEnv, "socks5h://127.0.0.1:11080")
		t.Setenv("NO_PROXY", "")
		t.Setenv("no_proxy", "")
		fn, err := proxyFunc("socks5h://127.0.0.1:9999", "socks5h://127.0.0.1:7777", func(string) {})
		if err != nil {
			t.Fatal(err)
		}
		u, err := fn(req)
		if err != nil || u == nil || u.Host != "127.0.0.1:9999" {
			t.Fatalf("-Proxy did not win: %v %v", u, err)
		}
	})

	t.Run("nothing set uses Go's own handling", func(t *testing.T) {
		t.Setenv(ProxyEnv, "")
		fn, err := proxyFunc("", "", func(string) {})
		if err != nil {
			t.Fatal(err)
		}
		// IDENTITY, NOT BEHAVIOUR, AND THAT IS NOT LAZINESS.
		//
		// The first version set HTTPS_PROXY here and asserted the returned
		// function honoured it. It passed alone and FAILED in the full suite,
		// because Go reads the proxy environment ONCE PER PROCESS behind a
		// sync.Once - whichever test runs first fixes the answer for every
		// test after it. A test that depends on suite order is worse than no
		// test.
		//
		// That is the same fact that made the first bypassed() impossible, hit
		// twice within ten minutes. So this asserts the only thing that is
		// actually true and stable: the standard function is returned
		// UNTOUCHED. What it then does is Go's contract, not ours to re-test.
		want := reflect.ValueOf(http.ProxyFromEnvironment).Pointer()
		got := reflect.ValueOf(fn).Pointer()
		if got != want {
			t.Error("with nothing tool-specific set, the transport must keep " +
				"http.ProxyFromEnvironment - that is the path CI takes")
		}
	})

	t.Run("the tool-specific variable wins over HTTPS_PROXY", func(t *testing.T) {
		t.Setenv("HTTPS_PROXY", "http://ci-proxy:3128")
		t.Setenv(ProxyEnv, "socks5h://127.0.0.1:9080")
		fn, _ := proxyFunc("", "", func(string) {})
		u, err := fn(req)
		if err != nil || u == nil || u.Host != "127.0.0.1:9080" {
			t.Errorf("%s did not win over HTTPS_PROXY: %v %v", ProxyEnv, u, err)
		}
	})

	t.Run("the flag wins over the variable", func(t *testing.T) {
		t.Setenv(ProxyEnv, "socks5h://127.0.0.1:9080")
		fn, _ := proxyFunc("socks5h://127.0.0.1:1080", "", func(string) {})
		u, _ := fn(req)
		if u == nil || u.Host != "127.0.0.1:1080" {
			t.Errorf("-Proxy did not win over %s: %v", ProxyEnv, u)
		}
	})
}

// NO_PROXY MUST SURVIVE. Losing it is silent and expensive: an entry is there
// because that host must NOT be tunnelled, and routing it anyway can send
// internal traffic somewhere it does not belong.
func TestNoProxyIsHonouredOnTheToolSpecificPath(t *testing.T) {
	t.Setenv(ProxyEnv, "socks5h://127.0.0.1:9080")
	t.Setenv("NO_PROXY", "internal.example.com")
	fn, _ := proxyFunc("", "", func(string) {})

	excluded, _ := http.NewRequest(http.MethodGet, "https://internal.example.com/x", nil)
	if u, _ := fn(excluded); u != nil {
		t.Errorf("NO_PROXY was ignored: the request would go via %v", u)
	}

	other, _ := http.NewRequest(http.MethodGet, "https://nexus.aws.example.com/x", nil)
	if u, _ := fn(other); u == nil {
		t.Error("a host NOT in NO_PROXY was refused the proxy")
	}
}

// A PROXY MUST NEVER BE USED FOR LOOPBACK, with or without NO_PROXY.
//
// Go's ProxyFromEnvironment refuses localhost and every loopback IP before it
// consults NO_PROXY at all. The tool-specific path re-implemented the NO_PROXY
// half of that and not this half, so setting NXRM_XFER_PROXY sent 127.0.0.1
// down the tunnel.
//
// MEASURED 2026-09-11 on the Mac Studio, where NXRM_XFER_PROXY lives
// permanently in the shell profile - which is the design, not a mistake. The
// test harness passes the environment through to the binary under test, so six
// tests dialled their own httptest servers through the SOCKS tunnel and failed
// with "socks connect tcp 127.0.0.1:9080->127.0.0.1:50542: EOF". That reads as
// a code fault and is not one.
//
// The cases below are the ones that actually occur: an httptest server, an
// IPv6 test server, a local Nexus by name, and a local Nexus on a odd port.
func TestLoopbackIsNeverProxied(t *testing.T) {
	for _, c := range []struct {
		url string
		why string
	}{
		{"http://127.0.0.1:50123/x", "an httptest server, which is how this bit"},
		{"http://127.0.0.1/x", "loopback without a port"},
		{"https://127.9.9.9/x", "all of 127.0.0.0/8 is loopback, not just .0.1"},
		{"http://[::1]:8081/x", "IPv6 loopback"},
		{"http://localhost:8081/nexus", "by name"},
		{"http://LOCALHOST:8081/nexus", "by name, and the name is case-insensitive"},
	} {
		t.Setenv(ProxyEnv, "socks5h://127.0.0.1:9080")
		t.Setenv("no_proxy", "")
		t.Setenv("NO_PROXY", "")
		fn, err := proxyFunc("", "", func(string) {})
		if err != nil {
			t.Fatal(err)
		}
		req, _ := http.NewRequest(http.MethodGet, c.url, nil)
		if u, _ := fn(req); u != nil {
			t.Errorf("%s was sent via the proxy %v (%s)", c.url, u, c.why)
		}
	}

	// An explicit -Proxy must not get past it either. A flag is a stronger
	// statement than an environment variable, but it is still not a reason to
	// tunnel a request to this machine.
	t.Setenv(ProxyEnv, "")
	fn, err := proxyFunc("socks5h://127.0.0.1:9080", "", func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	local, _ := http.NewRequest(http.MethodGet, "http://127.0.0.1:50123/x", nil)
	if u, _ := fn(local); u != nil {
		t.Errorf("-Proxy sent a loopback request via %v", u)
	}

	// And the rule must not leak: a real host still takes the proxy, or this
	// "fix" would have quietly disabled the tunnel altogether.
	remote, _ := http.NewRequest(http.MethodGet, "https://nexus.example.com/nexus", nil)
	if u, _ := fn(remote); u == nil {
		t.Error("a REAL host was refused the proxy - the loopback rule is too wide")
	}
}

// socks5 without the h resolves DNS LOCALLY, so an internal hostname fails in a
// way that looks like the server is down. Measured on this estate: curl with
// socks5 timed out where socks5h answered in 0.25s. Go accepts both, which is
// worse than rejecting one - the first test passes and hides it.
func TestSocks5WithoutTheHIsWarnedAbout(t *testing.T) {
	var got []string
	if _, err := proxyFunc("socks5://127.0.0.1:9080", "", func(m string) { got = append(got, m) }); err != nil {
		t.Fatal(err)
	}
	if len(got) == 0 {
		t.Fatal("socks5:// produced no warning")
	}
	joined := strings.Join(got, "\n")
	for _, want := range []string{"socks5h", "DNS", "socks5h://127.0.0.1:9080"} {
		if !strings.Contains(joined, want) {
			t.Errorf("the warning does not mention %q:\n%s", want, joined)
		}
	}

	// And socks5h itself must be silent, or the warning becomes noise people
	// learn to skip.
	var quiet []string
	_, _ = proxyFunc("socks5h://127.0.0.1:9080", "", func(m string) { quiet = append(quiet, m) })
	if len(quiet) != 0 {
		t.Errorf("socks5h:// warned anyway: %v", quiet)
	}
}

// A PROXY THAT WAS CONFIGURED AND SILENTLY IGNORED is how "could not reach
// Nexus" becomes an hour on the network instead of on a typo.
func TestAnUnusableProxyURLIsAnError(t *testing.T) {
	for _, bad := range []string{"not a url", "://", "socks5h://"} {
		if _, err := proxyFunc(bad, "", func(string) {}); err == nil {
			t.Errorf("%q was accepted as a proxy URL", bad)
		}
	}
}

// A caller's own Transport - a test fake - must not be silently replaced.
func TestSetProxyLeavesAForeignTransportAlone(t *testing.T) {
	c := New("https://example/nexus", "", "")
	c.HTTP = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, nil
	})}
	if err := c.SetProxy("socks5h://127.0.0.1:9080", "", func(string) {}); err != nil {
		t.Fatalf("SetProxy errored on a foreign transport: %v", err)
	}
	if _, ok := c.HTTP.Transport.(roundTripFunc); !ok {
		t.Error("a caller-supplied Transport was replaced")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// The NO_PROXY shapes that are actually used, and the one deliberately not
// implemented. Written after the first bypassed() could never work: it asked
// http.ProxyFromEnvironment by setting HTTPS_PROXY temporarily, and Go reads
// that environment ONCE per process behind a sync.Once.
func TestNoProxyShapes(t *testing.T) {
	for _, c := range []struct {
		noProxy string
		host    string
		bypass  bool
		why     string
	}{
		{"*", "anything.example.com", true, "star bypasses everything"},
		{"example.com", "example.com", true, "exact host"},
		{"example.com", "a.example.com", true, "subdomain of a bare entry"},
		{".example.com", "a.example.com", true, "leading dot is the same thing"},
		{"example.com", "notexample.com", false, "suffix must be on a dot boundary"},
		{"EXAMPLE.com", "a.Example.COM", true, "case-insensitive both ways"},
		{"a.com, b.com", "b.com", true, "comma-separated list"},
		{"  a.com ,, b.com ", "a.com", true, "spaces and empty entries"},
		{"other.com", "example.com", false, "no match means proxy it"},
		// Documented gap: a CIDR entry is not implemented, so traffic is
		// PROXIED rather than bypassed. Conservative on purpose.
		{"10.0.0.0/8", "10.0.0.7", false, "CIDR is not implemented, and says so"},
	} {
		// ORDER MATTERS, AND ONLY ON WINDOWS.
		//
		// Windows environment variables are CASE-INSENSITIVE: NO_PROXY and
		// no_proxy are one variable. Setting NO_PROXY and then clearing
		// no_proxy therefore wiped the value that had just been set, and every
		// bypass case failed - on Windows only. Linux passed, which is exactly
		// what the windows CI job exists to catch.
		//
		// Clearing first and setting second is correct on both: on Unix they
		// are two variables and the code reads NO_PROXY first anyway; on
		// Windows the second call simply wins.
		t.Setenv("no_proxy", "")
		t.Setenv("NO_PROXY", c.noProxy)
		req, _ := http.NewRequest(http.MethodGet, "https://"+c.host+"/x", nil)
		if got := bypassed(req); got != c.bypass {
			t.Errorf("NO_PROXY=%q host=%q -> bypass=%v, want %v (%s)",
				c.noProxy, c.host, got, c.bypass, c.why)
		}
	}
}

// A NO_PROXY ENTRY WRITTEN host:443 MUST MATCH AN ORDINARY https:// URL.
//
// This is the case the original TestNoProxyWithAPort missed, and it shipped a
// real bug for it. url.URL.Port() returns "" for https://host/x - the URL does
// not spell the port out - so "443" never equalled "" and the host was
// tunnelled despite being listed. curl, git and urllib all accept the
// host:443 spelling, and THIS REPO'S OWN DEFAULT SERVER has that exact shape:
// https://nexus.example.com/nexus, no explicit port.
//
// The old test passed because every URL in it already carried the port.
func TestNoProxyMatchesTheDefaultPortWhenTheURLOmitsIt(t *testing.T) {
	for _, c := range []struct {
		noProxy, url string
		bypass       bool
		why          string
	}{
		{"example.com:443", "https://example.com/x", true, "https default is 443, URL omits it"},
		{"example.com:443", "https://example.com:443/x", true, "and still works when spelled out"},
		{"example.com:80", "http://example.com/x", true, "http default is 80"},
		{"example.com:80", "https://example.com/x", false, "80 must NOT match an https request"},
		{"example.com:443", "http://example.com/x", false, "443 must NOT match an http request"},
		{"example.com:8081", "https://example.com/x", false, "a non-default port does not match a default one"},
		// The shape this repo actually uses.
		{"nexus.example.com:443", "https://nexus.example.com/nexus/service/rest/v1/status", true,
			"the tool's own default server, listed with its default port"},
	} {
		t.Setenv("no_proxy", "")
		t.Setenv("NO_PROXY", c.noProxy)
		req, _ := http.NewRequest(http.MethodGet, c.url, nil)
		if got := bypassed(req); got != c.bypass {
			t.Errorf("NO_PROXY=%q url=%q -> bypass=%v, want %v (%s)",
				c.noProxy, c.url, got, c.bypass, c.why)
		}
	}
}

// An entry may name a port, and then it must match only that port.
func TestNoProxyWithAPort(t *testing.T) {
	// Clear the lowercase spelling FIRST. On Windows the two names are one
	// variable, so setting NO_PROXY and then clearing no_proxy wipes the value
	// that was just set. Fixed in TestNoProxyShapes and missed here - one
	// instance of the pattern rather than the pattern.
	t.Setenv("no_proxy", "")
	t.Setenv("NO_PROXY", "example.com:8081")

	match, _ := http.NewRequest(http.MethodGet, "https://example.com:8081/x", nil)
	if !bypassed(match) {
		t.Error("a host:port entry did not match its own port")
	}
	other, _ := http.NewRequest(http.MethodGet, "https://example.com:9999/x", nil)
	if bypassed(other) {
		t.Error("a host:port entry matched a DIFFERENT port")
	}
}

// The lowercase spelling is as common as the uppercase one.
//
// UNIX ONLY. On Windows the two spellings are the SAME variable, so there is
// no fallback to test and the setup below cannot even express the situation.
// Skipped rather than deleted: the fallback is real everywhere else, and a
// deleted test is one nobody remembers to restore.
func TestLowercaseNoProxyIsRead(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows env vars are case-insensitive; NO_PROXY and no_proxy are one variable")
	}
	// THIS ORDER IS DELIBERATE AND CORRECT HERE, unlike the two tests above.
	// The point IS to leave NO_PROXY empty and set only the lowercase name, to
	// prove the fallback works. That is meaningless on Windows, where they are
	// one variable, which is why this skips there. A sweep for
	// "NO_PROXY then no_proxy" will flag this line: it is a false positive.
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "example.com")
	req, _ := http.NewRequest(http.MethodGet, "https://example.com/x", nil)
	if !bypassed(req) {
		t.Error("lowercase no_proxy was ignored")
	}
}

// SameHost DECIDES WHETHER THE PASSWORD IS SENT, so it is pinned exactly.
//
// It was duplicated: internal/xfer had a careful version and internal/nexus
// gained a weaker copy comparing u.Host with == - case-sensitive and blind to
// default ports. There is one implementation now, and these are the cases the
// weak copy got wrong.
func TestSameHostDecidesCredentialScope(t *testing.T) {
	for _, c := range []struct {
		api, other string
		same       bool
		why        string
	}{
		{"https://nexus.example.com/nexus", "https://nexus.example.com/repository/x", true,
			"same authority, different path"},
		{"https://NEXUS.example.com/nexus", "https://nexus.EXAMPLE.com/x", true,
			"hostname is case-insensitive - the weak copy said NO and withheld the password"},
		{"https://nexus.example.com/nexus", "https://nexus.example.com:443/x", true,
			"443 IS the default for https - the weak copy said NO"},
		{"http://nexus.example.com/nexus", "http://nexus.example.com:80/x", true,
			"80 is the default for http"},
		{"https://nexus.example.com/nexus", "https://nexus.example.com:8081/x", false,
			"a DIFFERENT port is a different listener, and nothing says it is our Nexus"},
		{"https://nexus.example.com/nexus", "http://nexus.example.com/x", false,
			"scheme must match - never send a password to plaintext"},
		{"https://nexus.example.com/nexus", "https://evil.example.com/x", false,
			"a different host is the whole reason this check exists"},
		{"https://nexus.example.com/nexus", "::not a url::", false,
			"an unparseable URL is not the same host"},
	} {
		if got := SameHost(c.api, c.other); got != c.same {
			t.Errorf("SameHost(%q,%q) = %v, want %v (%s)", c.api, c.other, got, c.same, c.why)
		}
	}
}
