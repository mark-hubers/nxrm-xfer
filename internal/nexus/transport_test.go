package nexus

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The header must arrive at the SERVER, not merely be set somewhere - so
// this drives the real Transport New() builds, against a real listener. A
// fake RoundTripper would replace the very layer being guarded.
func TestTheUserAgentReachesTheServer(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.UserAgent()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
	defer srv.Close()

	c := New(srv.URL, "", "")
	c.UserAgent = "nxrm-xfer/9.9.9 (test; origin=build)"
	resp, err := c.do(context.Background(), http.MethodGet, srv.URL+"/service/rest/v1/repositories")
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if got != "nxrm-xfer/9.9.9 (test; origin=build)" {
		t.Errorf("server saw User-Agent %q", got)
	}
}

// Assigning UserAgent AFTER New() has to take effect, because that is the
// only order the real code uses: newClient builds the client, then sets it.
// A wrapper that captured the string at construction would send the default
// forever and no test of New() alone would notice.
func TestUserAgentSetAfterNewTakesEffect(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.UserAgent()
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	c := New(srv.URL, "", "")
	if c.UserAgent != DefaultUserAgent {
		t.Fatalf("New() left UserAgent = %q", c.UserAgent)
	}
	c.UserAgent = "changed-later"
	resp, err := c.do(context.Background(), http.MethodGet, srv.URL+"/x")
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if got != "changed-later" {
		t.Errorf("server saw %q, so the wrapper captured the string once", got)
	}
}

// SetProxy reaches the Transport by type assertion and does nothing when it
// fails. Wrapping for the User-Agent puts a *transport in that slot, so
// without baseTransport the proxy is accepted, reported as set, and ignored.
func TestSetProxyStillReachesTheTransportThroughTheUserAgentWrapper(t *testing.T) {
	c := New("https://example/nexus", "", "")

	if _, bare := c.HTTP.Transport.(*http.Transport); bare {
		t.Fatal("New() no longer wraps the Transport - this test is now vacuous")
	}
	if err := c.SetProxy("socks5h://127.0.0.1:9080", "", func(string) {}); err != nil {
		t.Fatalf("SetProxy: %v", err)
	}

	tr, ok := baseTransport(c.HTTP.Transport).(*http.Transport)
	if !ok {
		t.Fatal("the real Transport is no longer reachable through the wrapper")
	}
	req, err := http.NewRequest(http.MethodGet, "https://example/nexus", nil)
	if err != nil {
		t.Fatalf("building the probe request: %v", err)
	}
	u, err := tr.Proxy(req)
	if err != nil {
		t.Fatalf("Proxy func errored: %v", err)
	}
	if u == nil || u.Host != "127.0.0.1:9080" {
		t.Errorf("the proxy was NOT configured: %v", u)
	}
}

// An explicit User-Agent on a request wins. Nothing sets one today, and that
// is the point: if some future call site needs its own, the wrapper must not
// quietly overwrite it.
func TestAnExplicitUserAgentIsNotOverwritten(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.UserAgent()
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	c := New(srv.URL, "", "")
	c.UserAgent = "wrapper-value"
	req, err := http.NewRequest(http.MethodGet, srv.URL+"/x", nil)
	if err != nil {
		t.Fatalf("building the request: %v", err)
	}
	req.Header.Set("User-Agent", "caller-value")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if got != "caller-value" {
		t.Errorf("the wrapper overwrote an explicit User-Agent: %q", got)
	}
}

// An empty UserAgent must not send an empty header. Go then supplies its own
// default, which is worse than ours but better than a blank field that reads
// in a log as a client that could not be identified at all.
func TestAnEmptyUserAgentLeavesTheRequestAlone(t *testing.T) {
	c := New("https://example/nexus", "", "")
	c.UserAgent = ""
	req, err := http.NewRequest(http.MethodGet, "https://example/nexus", nil)
	if err != nil {
		t.Fatalf("building the request: %v", err)
	}
	h, ok := c.HTTP.Transport.(*transport)
	if !ok {
		t.Fatal("New() did not wrap the Transport")
	}
	h.base = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if _, present := r.Header["User-Agent"]; present {
			t.Error("an empty UserAgent still set the header")
		}
		return &http.Response{StatusCode: 200, Body: http.NoBody, Header: http.Header{}}, nil
	})
	resp, err := h.RoundTrip(req)
	if err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
}

// A RoundTripper must not modify the request it is given - net/http says so,
// and the retry path hands the same request shape round more than once.
func TestTheWrapperDoesNotMutateTheCallersRequest(t *testing.T) {
	c := New("https://example/nexus", "", "")
	c.UserAgent = "stamped"
	h, ok := c.HTTP.Transport.(*transport)
	if !ok {
		t.Fatal("New() did not wrap the Transport")
	}
	h.base = roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: http.NoBody, Header: http.Header{}}, nil
	})

	req, err := http.NewRequest(http.MethodGet, "https://example/nexus", nil)
	if err != nil {
		t.Fatalf("building the request: %v", err)
	}
	resp, err := h.RoundTrip(req)
	if err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if _, present := req.Header["User-Agent"]; present {
		t.Error("the caller's own request was modified")
	}
}

// A redirect to a different authority must carry neither the credential nor
// the provenance. Go keeps Authorization across a redirect by comparing
// hostnames only, so a hop from one port to another keeps it; SameHost here
// counts the port. The redirect path is where the two disagreed.
func TestACrossAuthorityRedirectCarriesNeitherCredentialNorProvenance(t *testing.T) {
	var gotAuth, gotUA string
	var reached bool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached = true
		gotAuth = r.Header.Get("Authorization")
		gotUA = r.Header.Get("User-Agent")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer target.Close()

	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/elsewhere", http.StatusFound)
	}))
	defer origin.Close()

	c := New(origin.URL, "svc-upload", "not-a-real-secret")
	c.UserAgent = "nxrm-xfer/9.9.9 (test; origin=build; agent=fleet-pool; run=4471)"

	resp, err := c.do(context.Background(), http.MethodGet, origin.URL+"/service/rest/v1/repositories")
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if !reached {
		t.Fatal("the redirect was not followed - this test proves nothing as written")
	}
	if gotAuth != "" {
		t.Errorf("the credential crossed to another authority: %q", gotAuth)
	}
	if strings.Contains(gotUA, "origin=") || strings.Contains(gotUA, "agent=") ||
		strings.Contains(gotUA, "run=") {
		t.Errorf("provenance crossed to another authority: %q", gotUA)
	}
}

// The same-authority case must be untouched: a redirect within the configured
// Nexus still carries everything, or every ordinary download breaks.
func TestASameAuthorityRedirectKeepsBoth(t *testing.T) {
	var gotAuth, gotUA string
	mux := http.NewServeMux()
	mux.HandleFunc("/start", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/finish", http.StatusFound)
	})
	mux.HandleFunc("/finish", func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotUA = r.Header.Get("User-Agent")
		_, _ = w.Write([]byte(`{}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	c := New(srv.URL, "svc-upload", "not-a-real-secret")
	c.UserAgent = "nxrm-xfer/9.9.9 (test; origin=build)"

	resp, err := c.do(context.Background(), http.MethodGet, srv.URL+"/start")
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if gotAuth == "" {
		t.Error("a same-authority redirect lost the credential")
	}
	if gotUA != "nxrm-xfer/9.9.9 (test; origin=build)" {
		t.Errorf("a same-authority redirect lost the provenance: %q", gotUA)
	}
}

// The first response from the configured server is where the client learns
// what it is talking to. No extra request, no privilege.
func TestTheServerHeaderIsRecorded(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Server", "Nexus/3.83.1 (PRO)")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	c := New(srv.URL, "", "")
	resp, err := c.do(context.Background(), http.MethodGet, srv.URL+"/x")
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if c.Server != "Nexus/3.83.1 (PRO)" {
		t.Errorf("Server = %q", c.Server)
	}
}

// certServer serves TLS with a certificate that expires in the given number
// of days, so the warning can be tested against a real handshake.
func certServer(t *testing.T, days int) *httptest.Server {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Duration(days) * 24 * time.Hour),
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("cert: %v", err)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{}`))
	}))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	srv.StartTLS()
	return srv
}

// certClient trusts the test server's certificate and collects warnings.
func certClient(t *testing.T, srv *httptest.Server, warnDays int) (*Client, *[]string) {
	t.Helper()
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	c := New(srv.URL, "", "")
	tr, ok := baseTransport(c.HTTP.Transport).(*http.Transport)
	if !ok {
		t.Fatal("no *http.Transport under the wrapper")
	}
	tr.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	var warnings []string
	c.Warn = func(msg string) { warnings = append(warnings, msg) }
	c.CertWarnDays = warnDays
	return c, &warnings
}

// A certificate inside the warning window is announced, once, and names the
// host and the date. Outside the window, or with the check off, silence.
func TestACertificateNearExpiryWarnsOnce(t *testing.T) {
	srv := certServer(t, 5)
	defer srv.Close()
	c, warnings := certClient(t, srv, 10)

	for i := 0; i < 3; i++ {
		resp, err := c.do(context.Background(), http.MethodGet, srv.URL+"/x")
		if err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
		_ = resp.Body.Close()
	}
	if len(*warnings) != 1 {
		t.Fatalf("want exactly one warning, got %d: %v", len(*warnings), *warnings)
	}
	w := (*warnings)[0]
	for _, want := range []string{"-WARNING-", "127.0.0.1", "expires in 4 days", time.Now().Add(5 * 24 * time.Hour).UTC().Format("2006-01-02")} {
		if !strings.Contains(w, want) {
			t.Errorf("warning lacks %q: %s", want, w)
		}
	}
}

func TestACertificateOutsideTheWindowIsSilent(t *testing.T) {
	srv := certServer(t, 90)
	defer srv.Close()
	c, warnings := certClient(t, srv, 10)
	resp, err := c.do(context.Background(), http.MethodGet, srv.URL+"/x")
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	_ = resp.Body.Close()
	if len(*warnings) != 0 {
		t.Errorf("a healthy certificate produced a warning: %v", *warnings)
	}
}

func TestCertWarningCanBeTurnedOff(t *testing.T) {
	srv := certServer(t, 2)
	defer srv.Close()
	c, warnings := certClient(t, srv, 0)
	resp, err := c.do(context.Background(), http.MethodGet, srv.URL+"/x")
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	_ = resp.Body.Close()
	if len(*warnings) != 0 {
		t.Errorf("CertWarnDays=0 still warned: %v", *warnings)
	}
}
