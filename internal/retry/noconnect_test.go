package retry

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mark-hubers/nxrm-xfer/internal/fakesocks"
)

// closedPort returns an address on loopback that refuses connections.
func closedPort(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	return addr
}

// Real errors from real dials, not hand-built ones: the classification has
// to match what net and net/http actually return.
func TestNoConnectionNamesWhatDidNotAnswer(t *testing.T) {
	addr := closedPort(t)
	_, refused := net.Dial("tcp", addr)
	// A deadline already past is checked before any connect is tried, so
	// this is a dial timeout every time, never a race with the refusal.
	gone, cancel := context.WithDeadline(context.Background(), time.Unix(1, 0))
	defer cancel()
	_, timedOut := (&net.Dialer{}).DialContext(gone, "tcp", addr)
	_, viaHTTP := direct().Get("http://" + addr + "/")
	proxied := &http.Client{Transport: &http.Transport{
		Proxy: http.ProxyURL(&url.URL{Scheme: "http", Host: addr})}}
	_, viaProxy := proxied.Get("http://nexus.example.com/")
	// What Windows returns, built by hand so every OS checks it.
	windows := &net.OpError{Op: "dial", Net: "tcp", Addr: &net.TCPAddr{IP: net.IPv4(10, 0, 0, 1), Port: 443},
		Err: &os.SyscallError{Syscall: "connectex", Err: syscall.Errno(10061)}}

	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"refused", refused, addr + " refused the connection"},
		{"refused through net/http", viaHTTP, addr + " refused the connection"},
		{"dead proxy, wrapped as proxyconnect", viaProxy, addr + " refused the connection"},
		{"refused on Windows", windows, "10.0.0.1:443 refused the connection"},
		{"dial timeout", timedOut, "no answer from " + addr},
	} {
		why, ok := NoConnection(tc.err)
		if !ok || !strings.Contains(why, tc.want) {
			t.Errorf("%s: NoConnection(%v) = %q, %v; want it to contain %q",
				tc.name, tc.err, why, ok, tc.want)
		}
	}

	for _, err := range []error{
		nil,
		errors.New("HTTP 502"),
		context.Canceled,
	} {
		if why, ok := NoConnection(err); ok {
			t.Errorf("NoConnection(%v) = %q, true; only a connection that was never made counts", err, why)
		}
	}
}

// direct is a client that ignores proxy settings in the environment: through
// a proxy the failure would be the proxy's, not the one under test.
func direct() *http.Client {
	return &http.Client{Transport: &http.Transport{Proxy: nil}}
}

// .invalid is reserved (RFC 6761): no resolver may answer it.
func TestHostNotFoundIsOnlyANameThatDoesNotExist(t *testing.T) {
	_, err := direct().Get("http://nxrm-xfer-test.invalid/")
	if !HostNotFound(err) {
		t.Fatalf("HostNotFound(%v) = false; a name that does not exist cannot start existing on retry", err)
	}
	if why, _ := NoConnection(err); !strings.Contains(why, "cannot find host nxrm-xfer-test.invalid") {
		t.Errorf("NoConnection = %q; want it to name the host", why)
	}
	// A resolver that failed is not the same answer, and stays retryable.
	if HostNotFound(&net.DNSError{Name: "x", IsTimeout: true}) {
		t.Error("a DNS timeout was treated as a name that does not exist")
	}
}

// Notify hears about connection failures only: a 502 retried under
// -Concurrency would print once per file.
func TestDoAnnouncesOnlyRetriesThatNeverConnected(t *testing.T) {
	addr := closedPort(t)
	var heard []string
	p := Policy{
		Attempts: 3,
		Schedule: []time.Duration{time.Millisecond},
		Max:      time.Second,
		Notify: func(why string, _ time.Duration, next, total int) {
			heard = append(heard, why)
		},
	}
	n := 0
	got, err := Do(context.Background(), p, nil, "GET", func() (*http.Response, error) {
		n++
		if n == 1 {
			return direct().Get("http://" + addr + "/")
		}
		return resp("502", nil), nil
	})
	if err != nil || got == nil || got.StatusCode != 502 {
		t.Fatalf("Do = %v, %v; want the last 502 back", got, err)
	}
	if err := got.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if len(heard) != 1 || !strings.Contains(heard[0], "refused the connection") {
		t.Errorf("Notify heard %q; want exactly the one refused connection, not the 502", heard)
	}
}

// throughSocks is a GET through a SOCKS proxy that answers every CONNECT
// with reply: what an ssh -D tunnel says when its far end cannot get there.
func throughSocks(t *testing.T, reply byte) error {
	t.Helper()
	proxy := fakesocks.Failing(t, reply)
	c := &http.Client{Transport: &http.Transport{
		Proxy: http.ProxyURL(&url.URL{Scheme: "socks5h", Host: proxy})}}
	resp, err := c.Get("http://nexus.example.com/")
	if err == nil {
		_ = resp.Body.Close()
		t.Fatal("a GET through a failing SOCKS proxy succeeded")
	}
	return err
}

// The tunnel is up and says why it could not get through. Missed at first:
// net/http reports it as "socks connect", not as a dial.
func TestASocksProxyThatCannotGetThroughIsNamed(t *testing.T) {
	err := throughSocks(t, fakesocks.HostUnreachable)
	why, ok := NoConnection(err)
	if !ok || !strings.HasPrefix(why, "the proxy at 127.0.0.1:") ||
		!strings.HasSuffix(why, " could not reach nexus.example.com:80 (host unreachable)") {
		t.Errorf("NoConnection(%v) = %q, %v; want the proxy, the server and the proxy's reason", err, why, ok)
	}
	if !ThroughProxy(err) {
		t.Error("ThroughProxy = false for a proxy that answered")
	}
	// What an ssh -D tunnel does: no reply, just a close.
	err = throughSocks(t, fakesocks.NoReply)
	if why, _ := NoConnection(err); !strings.HasSuffix(why, "(it closed the connection)") {
		t.Errorf("NoConnection(%v) = %q; want the close said in words, not EOF", err, why)
	}
}

// A connect that gets no answer is tried twice, whatever -Retry says: the
// later tries hit the same wall. A refusal keeps the schedule, because a
// server restarting refuses and then comes back.
func TestAConnectThatGetsNoAnswerIsTriedTwice(t *testing.T) {
	addr := closedPort(t)
	timedOut := &net.OpError{Op: "dial", Net: "tcp", Addr: &net.TCPAddr{IP: net.IPv4(10, 0, 0, 1), Port: 443},
		Err: os.ErrDeadlineExceeded}
	_, refused := direct().Get("http://" + addr + "/")
	unreachable := throughSocks(t, fakesocks.HostUnreachable)
	refusedBehind := throughSocks(t, fakesocks.ConnectionRefused)

	for _, tc := range []struct {
		name string
		err  error
		want int
	}{
		{"dial timeout", timedOut, 2},
		{"refused", refused, 4},
		{"proxy cannot reach the server", unreachable, 2},
		{"ssh tunnel closes without a reply", throughSocks(t, fakesocks.NoReply), 2},
		{"refused behind the proxy", refusedBehind, 4},
	} {
		var total int
		p := Policy{
			Attempts: 4,
			Schedule: []time.Duration{time.Millisecond},
			Max:      time.Second,
			sleep:    func(time.Duration) {},
			Notify:   func(_ string, _ time.Duration, _, all int) { total = all },
		}
		calls := 0
		_, err := Do(context.Background(), p, nil, "GET", func() (*http.Response, error) {
			calls++
			return nil, tc.err
		})
		if err == nil || calls != tc.want || total != tc.want {
			t.Errorf("%s: %d calls, Notify said %d in all, err %v; want %d", tc.name, calls, total, err, tc.want)
		}
	}

	// -Retry 1 means one try, and stays that.
	if n := (Policy{Attempts: 1}).AttemptsFor(timedOut); n != 1 {
		t.Errorf("AttemptsFor with Attempts 1 = %d, want 1", n)
	}
}
