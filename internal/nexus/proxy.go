package nexus

// A PROXY SETTING THAT IS ONLY FOR THIS TOOL.
//
// Go already honours HTTPS_PROXY, HTTP_PROXY and NO_PROXY, and that is kept -
// it is what a CI runner and a corporate laptop already set, and taking it away
// would break both. This adds a way to point ONLY nxrm-xfer at a proxy.
//
// # WHY THAT IS WORTH HAVING, RATHER THAN JUST SETTING HTTPS_PROXY
//
// HTTPS_PROXY is global. Exporting it in a shell profile sends curl, brew, git,
// every language's package manager and every other tool down the same tunnel -
// which is slower, and breaks all of them the moment the tunnel is down. So in
// practice it gets set by hand for each session and forgotten, which is exactly
// how "could not reach Nexus" turns into an hour of network debugging.
//
// NXRM_XFER_PROXY can live permanently in a shell profile on a laptop that
// sometimes needs a tunnel, because nothing else reads it. When the tunnel is
// down the failure is nxrm-xfer's alone, and it says so.
//
// # THE ONE THAT COSTS PEOPLE AN AFTERNOON
//
// A SOCKS proxy must be socks5h://, not socks5://. The h resolves DNS AT THE
// PROXY. An internal hostname does not resolve on a laptop off the VPN, so
// plain socks5 fails in a way that looks like the server is down rather than
// like a name that cannot be looked up. Measured on this estate: curl with
// socks5 timed out against nexus.example.com while socks5h answered in a
// quarter of a second.
//
// Go is forgiving and accepts both, which is worse, not better: the first test
// passes and hides the problem until somebody uses a host the local resolver
// has never heard of. So a socks5:// URL is warned about, by name, with the
// fix.
//
// # WHAT THIS FILE RE-IMPLEMENTS, AND WHAT IT ONCE FORGOT TO
//
// Taking over the Proxy function means taking over ALL of Go's rules about
// when not to proxy, not just the famous one. There are two:
//
//	loopback   localhost and any loopback IP are NEVER proxied, and that is
//	           decided BEFORE NO_PROXY is even read
//	NO_PROXY   the listed hosts are not proxied
//
// Only the second was re-implemented at first. The result was that setting
// NXRM_XFER_PROXY - which this file's own design invites you to do permanently
// in a shell profile - sent every request to 127.0.0.1 down the tunnel. See
// isLoopbackHost for the measurement that found it.
//
// The general lesson is worth more than the fix: replacing a standard library
// function means inheriting its whole contract, including the parts nobody
// thinks of as a feature. Write down what is NOT implemented, the way the
// NO_PROXY CIDR gap below is written down. The gap that is not written down is
// the one that ships.

import (
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/mark-hubers/nxrm-xfer/internal/dbg"
)

// ProxyEnv is the tool-specific proxy variable. Deliberately not one of the
// standard names: setting those affects every program on the machine.
const ProxyEnv = "NXRM_XFER_PROXY"

// proxyFunc returns the Proxy function for the transport.
//
// explicit wins when set - that is -Proxy or a Proxy key in a profile - then
// NXRM_XFER_PROXY, then a proxy recorded on the named server's config entry,
// then the standard variables Go already reads.
//
// THE SERVER'S CONFIG PROXY SITS BELOW THE ENVIRONMENT ON PURPOSE - Mark's
// call, 2026-09-03. A config entry describes how a server is USUALLY reached;
// the environment describes the machine RIGHT NOW (a tunnel just opened on a
// different port, say). The session must be able to overrule the file without
// editing it, and a server entry with no proxy line must leave today's
// env-driven behaviour exactly as it was.
//
// NO_PROXY IS HONOURED IN EVERY CASE. Losing it would be a silent, expensive
// regression: a NO_PROXY entry usually exists because that host must NOT be
// tunnelled, and routing it anyway can send internal traffic somewhere it does
// not belong. Go applies NO_PROXY inside ProxyFromEnvironment, so the explicit
// path re-implements that check rather than skipping it.
func proxyFunc(explicit, serverProxy string, warn func(string)) (func(*http.Request) (*url.URL, error), error) {
	chosen, source := explicit, "-Proxy"
	if chosen == "" {
		chosen, source = os.Getenv(ProxyEnv), ProxyEnv
	}
	if chosen == "" {
		chosen, source = serverProxy, "the server's config entry"
	}
	if chosen == "" {
		// Nothing tool-specific. Go's own handling, unchanged, including
		// NO_PROXY. This is the path CI takes and it must stay untouched.
		return http.ProxyFromEnvironment, nil
	}

	u, err := url.Parse(chosen)
	if err != nil || u.Host == "" {
		// Redacted here too: an error message is the line somebody pastes
		// into a ticket, and a malformed URL can still carry a password.
		return nil, fmt.Errorf(
			"%s is not a usable proxy URL: %q\n"+
				"            Expected something like socks5h://127.0.0.1:9080\n"+
				"            or http://proxy.example.com:3128",
			source, dbg.RedactURL(chosen, false))
	}

	if u.Scheme == "socks5" && warn != nil {
		warn(fmt.Sprintf(
			"-WARNING- %s uses socks5://, which resolves DNS LOCALLY.\n"+
				"             An internal hostname will not resolve off the VPN, and the\n"+
				"             failure looks like the server is down. Use socks5h:// - the\n"+
				"             h resolves the name AT the proxy:\n"+
				"                 %s", source,
			strings.Replace(dbg.RedactURL(chosen, false), "socks5://", "socks5h://", 1)))
	}

	return func(r *http.Request) (*url.URL, error) {
		// Loopback first, then NO_PROXY. Neither must be tunnelled, whatever
		// else is configured.
		if isLoopbackHost(r.URL.Hostname()) || bypassed(r) {
			return nil, nil
		}
		return u, nil
	}, nil
}

// isLoopbackHost reports whether this host is the machine itself.
//
// A PROXY MUST NEVER BE USED FOR LOOPBACK, and this function exists because
// dropping that rule cost a day.
//
// Go's own ProxyFromEnvironment refuses to proxy "localhost" or any loopback
// IP, and it does so BEFORE it consults NO_PROXY - see useProxy in
// golang.org/x/net/http/httpproxy. bypassed() below re-implements the NO_PROXY
// half of that function and did not re-implement this half, so the moment
// NXRM_XFER_PROXY was set, every request to 127.0.0.1 was sent down the tunnel.
//
// MEASURED 2026-09-11 on the Mac Studio. NXRM_XFER_PROXY lives permanently in
// Mark's shell profile, which is the whole point of the design - and the test
// suite passes its environment through to the binary under test, so six tests
// dialled their own httptest servers through the SOCKS tunnel and failed with
//
//	socks connect tcp 127.0.0.1:9080->127.0.0.1:50542: EOF
//
// That reads as a code fault and is not one. The tests were the visible
// victim; anyone running a local Nexus, or any future local fixture, hits the
// same wall for the same reason.
//
// A hostname that merely LOOKS local is not enough - only "localhost" by name,
// or an address net.IP agrees is a loopback address, which covers all of
// 127.0.0.0/8 and ::1. Anything else is a real host and takes the proxy.
func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// bypassed reports whether NO_PROXY excludes this request's host.
//
// # WHY THIS IS HAND-WRITTEN AND NOT BORROWED
//
// The first version asked http.ProxyFromEnvironment by setting HTTPS_PROXY
// temporarily and seeing whether it returned nil. It could never work: Go reads
// the proxy environment ONCE per process behind a sync.Once, so the temporary
// value was never seen. The test caught it immediately - NO_PROXY was ignored
// entirely, which is the silent, expensive failure this function exists to
// prevent.
//
// golang.org/x/net/http/httpproxy does this properly, and is not usable here:
// no dependencies is a founding decision of this tool, made so it works on a
// build box where installing anything needs admin.
//
// So this implements the subset that is actually used, and DOCUMENTS what it
// does not do:
//
//   - bypass everything
//     example.com       that host, and any subdomain of it
//     .example.com      the same - a leading dot is the traditional spelling
//     host:8081         only that host on that port
//     10.0.0.7          that address
//
// NOT supported: CIDR ranges like 10.0.0.0/8. An entry with a slash is treated
// as no match, so traffic is PROXIED rather than bypassed. That is the
// conservative direction for a tool that only ever talks to one Nexus: it can
// make a request take the tunnel unnecessarily, but it cannot silently route a
// host somewhere it was meant never to go... which is the failure that matters.
func bypassed(r *http.Request) bool {
	noProxy := os.Getenv("NO_PROXY")
	if noProxy == "" {
		noProxy = os.Getenv("no_proxy")
	}
	if noProxy == "" {
		return false
	}

	host := strings.ToLower(r.URL.Hostname())
	// THE EFFECTIVE PORT, NOT URL.Port().
	//
	// url.URL.Port() returns "" for https://host/x, because the URL does not
	// spell the port out - which is true of nearly every real request,
	// including this tool's own default server. So a NO_PROXY entry written
	// host:443 - the spelling curl, git and urllib all accept - never matched,
	// and the host was tunnelled anyway.
	//
	// That is exactly the failure this function's own comment says must never
	// happen. It shipped because the test only exercised a URL that ALREADY
	// carried an explicit port, so the gap had no coverage.
	//
	// effectivePort supplies the scheme's default, and it is the same function
	// SameHost uses for the same reason - one notion of "which port is this
	// really on" in this package, not two.
	port := effectivePort(r.URL)

	for _, entry := range strings.Split(noProxy, ",") {
		entry = strings.ToLower(strings.TrimSpace(entry))
		if entry == "" {
			continue
		}
		if entry == "*" {
			return true
		}
		if strings.Contains(entry, "/") {
			// A CIDR range. Not implemented; see the comment above.
			continue
		}

		// An entry may name a port. Without one it matches any port.
		//
		// IPv6 needs its own splitting: "[::1]" cut at the FIRST colon
		// produced host "[" and the entry silently never matched, so the
		// request WAS proxied despite NO_PROXY - found by a release review
		// running the stdlib side by side. Bracketed form may carry a port
		// after the bracket; a bare form with multiple colons is all host.
		entryHost, entryPort := entry, ""
		switch {
		case strings.HasPrefix(entry, "["):
			if h, rest, ok := strings.Cut(entry[1:], "]"); ok {
				entryHost = h
				entryPort = strings.TrimPrefix(rest, ":")
			}
		case strings.Count(entry, ":") > 1:
			// A bare IPv6 literal: every colon is part of the address.
		default:
			if h, p, ok := strings.Cut(entry, ":"); ok {
				entryHost, entryPort = h, p
			}
		}
		// An entry without a port matches any port. One with a port must match
		// the port the request is REALLY on, default included.
		if entryPort != "" && entryPort != port {
			continue
		}

		entryHost = strings.TrimPrefix(entryHost, ".")
		if host == entryHost {
			return true
		}
		// Suffix matching is for domain names. An address names only itself.
		if net.ParseIP(host) == nil && net.ParseIP(entryHost) == nil &&
			strings.HasSuffix(host, "."+entryHost) {
			return true
		}
	}
	return false
}
