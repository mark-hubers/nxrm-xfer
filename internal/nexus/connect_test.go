package nexus

import (
	"context"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/mark-hubers/nxrm-xfer/internal/retry"
)

// A custom Transport has no connect limit unless it is given one. Without it
// a host that drops packets waited out the OS default, 75s on macOS, every
// attempt. Checked through the wrapper, the way requests reach it.
func TestNewClientBoundsTheConnect(t *testing.T) {
	c := New("https://nexus.example", "", "")
	tr, ok := baseTransport(c.HTTP.Transport).(*http.Transport)
	if !ok {
		t.Fatalf("transport is %T, want *http.Transport underneath", c.HTTP.Transport)
	}
	if tr.DialContext == nil {
		t.Fatal("no DialContext: the connect has no time limit")
	}
	// SetProxy must not drop it: it edits Proxy on the same Transport.
	if err := c.SetProxy("http://127.0.0.1:3128", "", nil); err != nil {
		t.Fatal(err)
	}
	if baseTransport(c.HTTP.Transport).(*http.Transport).DialContext == nil {
		t.Fatal("SetProxy dropped the connect limit")
	}
}

// When the repository-format lookup cannot connect at all, the listing must
// stop there. It used to fall through to the search and spend a second full
// retry budget on the same dead server: -SelfUpdate took twice as long.
func TestAnUnreachableServerCostsOneRetryBudget(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}

	for name, call := range map[string]func(*Client) error{
		"ListAssetsUnder": func(c *Client) error {
			_, err := c.ListAssetsUnder(context.Background(), "raw-hosted", "/a/b")
			return err
		},
		"FindAsset": func(c *Client) error {
			_, err := c.FindAsset(context.Background(), "raw-hosted", "/a/b/c.txt")
			return err
		},
	} {
		c := New("http://"+addr, "", "")
		retries := 0
		c.Retry = retry.Policy{
			Attempts: 2,
			Schedule: []time.Duration{time.Millisecond},
			Max:      time.Second,
			Notify:   func(string, time.Duration, int, int) { retries++ },
		}
		err := call(c)
		if _, down := retry.NoConnection(err); !down {
			t.Errorf("%s: err = %v; want the connection failure itself", name, err)
		}
		if retries != 1 {
			t.Errorf("%s: %d retries announced; want 1, one budget of 2 attempts", name, retries)
		}
	}
}
