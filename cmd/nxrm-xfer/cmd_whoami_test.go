package main

import (
	"testing"

	"github.com/mark-hubers/nxrm-xfer/internal/nexus"
)

// The public proxy answers with nginx's own Server header. That is not a
// Nexus version and must not be printed as one.
func TestServerVersionDistinguishesAProxyFromNexus(t *testing.T) {
	for header, want := range map[string]string{
		"":                      "(version not disclosed)",
		"Nexus/3.83.1-03 (PRO)": "Nexus/3.83.1-03 (PRO)",
		"nginx/1.30.4":          "(version not disclosed; fronted by nginx/1.30.4)",
	} {
		if got := serverVersion(&nexus.Client{Server: header}); got != want {
			t.Errorf("Server %q: got %q, want %q", header, got, want)
		}
	}
	if nexusVersion("nginx/1.30.4") != "" {
		t.Error("a proxy header was reported as a Nexus version")
	}
}
