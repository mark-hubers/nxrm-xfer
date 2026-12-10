package xfer

import "testing"

// Credentials are attached only when the download URL points at the same host
// AND scheme as the API.
//
// asset.DownloadURL is whatever the search API put in its JSON. A compromised
// Nexus, a rewriting proxy, or a misconfigured baseUrl returning
// "http://collector/x" collected the service-account password in cleartext on
// the first pull.
func TestSameHostGuardsTheCredential(t *testing.T) {
	const api = "https://nexus.example.com/nexus"

	for name, c := range map[string]struct {
		url  string
		want bool
	}{
		"same host and scheme": {"https://nexus.example.com/repository/x", true},

		// The port is part of the authority. Another port on the same hostname
		// is another listener, and nothing says it is the Nexus the credential
		// was issued for. This case used to be true - recording what the code
		// happened to do, with nothing defending it - and the first WIRED test
		// with a credentialed client showed the password crossing ports.
		//
		// The legitimate mismatch (a Nexus whose baseUrl names its container
		// port instead of the proxy) gets the guard's documented behaviour for
		// every mismatch: credential withheld, warning printed, anonymous
		// content still works, credentialed content fails with a 401 that says
		// why - rather than succeeding at the cost of the password.
		"same host, other port": {"https://nexus.example.com:8081/x", false},

		// The default port and no port are the SAME listener on the wire, so
		// they must compare equal or the guard breaks working setups.
		"explicit default port": {"https://nexus.example.com:443/x", true},
		"different host":        {"https://collector.evil/x", false},
		"downgraded to http":    {"http://nexus.example.com/x", false},
		"lookalike host":        {"https://nexus.example.com.evil/x", false},
		"unparseable":           {"://not a url", false},
		"empty":                 {"", false},
	} {
		if got := sameHost(api, c.url); got != c.want {
			t.Errorf("%s: sameHost(%q) = %v, want %v", name, c.url, got, c.want)
		}
	}
}

// The message must identify both sides without leaking the asset path.
func TestHostOfShowsSchemeAndHostOnly(t *testing.T) {
	got := hostOf("https://nexus.example.com/repository/secret-project/thing.jar")
	if got != "https://nexus.example.com" {
		t.Errorf("hostOf = %q", got)
	}
	if hostOf("://bad") == "" {
		t.Error("an unparseable URL produced an empty label")
	}
}
