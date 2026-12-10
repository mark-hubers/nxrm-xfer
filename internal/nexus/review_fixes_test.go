package nexus

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The browse endpoint answers 406 to a JSON Accept. A request that is retried
// on the corrected context path must ask for the same type it asked for first.
func TestContextPathRetryKeepsTheAcceptHeader(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/nexus/service/rest/v1/status":
			w.WriteHeader(http.StatusOK)
		case strings.HasPrefix(r.URL.Path, "/nexus/service/rest/repository/browse/"):
			if !strings.Contains(r.Header.Get("Accept"), "text/html") {
				w.WriteHeader(http.StatusNotAcceptable)
				return
			}
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := clientFor(srv.URL)
	resp, err := c.doAccept(context.Background(), http.MethodGet,
		srv.URL+"/service/rest/repository/browse/r/", "text/html")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("retry on the corrected path got HTTP %d, want 200", resp.StatusCode)
	}
}

func TestSocks5ProxyWithNoWarnFunctionDoesNotPanic(t *testing.T) {
	if _, err := proxyFunc("socks5://127.0.0.1:9", "", nil); err != nil {
		t.Fatal(err)
	}
}

func TestRepositoryNameIsEscapedInContentURL(t *testing.T) {
	c := clientFor("http://example")
	got := c.contentURL("a/b?c#d", "/x.txt")
	if want := "http://example/repository/a%2Fb%3Fc%23d/x.txt"; got != want {
		t.Errorf("contentURL\n   got  %s\n   want %s", got, want)
	}
}

func TestBrowseEscapesTheRepositoryName(t *testing.T) {
	var asked string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = r.URL.EscapedPath()
		if r.URL.RawQuery != "" {
			asked += "?" + r.URL.RawQuery
		}
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()

	c := clientFor(srv.URL)
	c.baseTried = true
	_, _ = c.BrowseAssetsUnder(context.Background(), "a?b", "/dir")
	if want := "/service/rest/repository/browse/a%3Fb/dir/"; asked != want {
		t.Errorf("browse asked for %q, want %q", asked, want)
	}
}

// An IP address in NO_PROXY names that address. It is not a domain suffix.
func TestNoProxyIPEntriesMatchOnlyThatAddress(t *testing.T) {
	for _, c := range []struct {
		noProxy, host string
		bypass        bool
	}{
		{"10.0.0.7", "10.0.0.7", true},
		{"1.2.3.4", "10.1.2.3.4", false},
		{"10.0.0.7", "evil.10.0.0.7", false},
		{"0.7", "10.0.0.7", false},
		{"example.com", "a.example.com", true},
	} {
		t.Setenv("no_proxy", "")
		t.Setenv("NO_PROXY", c.noProxy)
		req, _ := http.NewRequest(http.MethodGet, "https://"+c.host+"/x", nil)
		if got := bypassed(req); got != c.bypass {
			t.Errorf("NO_PROXY=%q host=%q -> bypass=%v, want %v", c.noProxy, c.host, got, c.bypass)
		}
	}
}

// Nexus reports a content-selector denial as HTTP 400 with "Not authorized"
// in the body. The calls that change the server must report it as a
// credential problem, the same as the calls that read.
func TestMutatingCallsSeeANotAuthorizedBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte("Not authorized for requested path"))
	}))
	defer srv.Close()

	c := clientFor(srv.URL)
	c.baseTried = true
	ctx := context.Background()
	q := func() *Query { return NewQuery().Repository("r").Name("n") }

	calls := map[string]func() error{
		"CreateTag": func() error { return c.CreateTag(ctx, "t", nil) },
		"DeleteTag": func() error { return c.DeleteTag(ctx, "t") },
		"AssociateTag": func() error {
			_, err := c.AssociateTag(ctx, "t", q())
			return err
		},
		"StagingMove": func() error {
			_, err := c.StagingMove(ctx, "dest", q())
			return err
		},
	}
	for name, call := range calls {
		if err := call(); !errors.Is(err, ErrUnauthorised) {
			t.Errorf("%s: got %v, want an ErrUnauthorised", name, err)
		}
	}
}
