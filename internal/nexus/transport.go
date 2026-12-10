package nexus

import (
	"net/http"

	"github.com/mark-hubers/nxrm-xfer/internal/retry"
)

// DefaultUserAgent is what a client sends when nobody sets anything better.
// It replaces Go's "Go-http-client/2.0", which is indistinguishable from any
// other program written in Go.
const DefaultUserAgent = "nxrm-xfer"

// transport is the one point every request passes through. It stamps the
// User-Agent onto requests bound for the configured Nexus, strips credentials
// and provenance from requests that are not, and hands the first same-server
// response to the client for inspection.
//
// It wraps the Transport rather than editing the six places that build
// requests, because a wrapper cannot be forgotten by the seventh.
type transport struct {
	base http.RoundTripper

	// Closures, not values: the User-Agent is assigned after New(), and a
	// context-path correction can replace the base URL mid-run.
	ua      func() string
	apiBase func() string

	// first sees the first response from the configured server. The client
	// reads the certificate and the Server header off it, at the cost of no
	// extra request.
	first func(*http.Request, *http.Response)
}

// RoundTrip implements http.RoundTripper.
//
// THE AUTHORITY CHECK IS THE POINT. Go follows redirects inside http.Client
// and decides whether to carry Authorization across one by comparing
// HOSTNAMES ONLY, while SameHost here counts the port - a different listener
// on the same machine is not the Nexus the credential was issued for. The
// guards on the initial URL enforce that; redirects happen after they run, so
// this is where the rule gets applied.
func (t *transport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL == nil {
		return t.base.RoundTrip(req)
	}
	same := t.apiBase != nil && SameHost(t.apiBase(), req.URL.String())

	ua := t.ua()
	addUA := same && ua != "" && req.Header.Get("User-Agent") == ""
	stripAuth := !same && req.Header.Get("Authorization") != ""
	stripUA := !same && req.Header.Get("User-Agent") != ""

	if addUA || stripAuth || stripUA {
		// A RoundTripper must not modify the request it is handed, and the
		// retry path reuses requests across attempts.
		req = req.Clone(req.Context())
		if req.Header == nil {
			req.Header = make(http.Header)
		}
		if stripAuth {
			req.Header.Del("Authorization")
		}
		if stripUA {
			// Falls back to Go's own User-Agent, which identifies nothing.
			// Deleting it entirely would be a fingerprint of its own.
			req.Header.Del("User-Agent")
		}
		if addUA {
			req.Header.Set("User-Agent", ua)
		}
	}

	resp, err := t.base.RoundTrip(req)
	if retry.HostNotFound(err) {
		// Marked here, the one place every request passes, so the upload
		// loop's own retry sees it too and not only retry.Do.
		return nil, retry.Fatal(err)
	}
	if err == nil && same && t.first != nil {
		t.first(req, resp)
	}
	return resp, err
}

// baseTransport reaches the real Transport through any wrapper.
//
// SetProxy configures the proxy by type-asserting to *http.Transport and
// silently does nothing when that fails - correct for a caller's own
// Transport, catastrophic for ours. Without this, a configured proxy would be
// accepted, reported as set, and ignored.
func baseTransport(rt http.RoundTripper) http.RoundTripper {
	for {
		t, ok := rt.(*transport)
		if !ok {
			return rt
		}
		rt = t.base
	}
}
