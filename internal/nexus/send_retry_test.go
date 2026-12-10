package nexus

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mark-hubers/nxrm-xfer/internal/retry"
)

// fastPolicy retries without waiting. The schedule is exercised by the retry
// package's own tests; making these wait 5s+15s would buy nothing and cost
// twenty seconds per run.
func fastPolicy(attempts int) retry.Policy {
	return retry.Policy{Attempts: attempts, Base: time.Nanosecond}
}

// The MUTATING path retries a transient failure, exactly as the read path does.
//
// # WHY THIS WAS MISSING AND WHY IT MATTERS
//
// send() was a bare c.HTTP.Do. Every mutating command - promote, tag apply,
// tag unapply, tag create, tag delete - therefore gave up on the FIRST 429 or
// 5xx, while three documents said otherwise:
//
//	nxrm-xfer.md   "A Retry-After header ... is honoured on every operation"
//	help.go        the -AiHelp briefing, which is a MACHINE contract
//	README.md      the retry paragraph
//
// A load balancer between here and Nexus returns a 502 sooner or later. A
// promotion that dies on the first one, in a tool whose own briefing promises
// four attempts, sends an agent down the wrong branch and a person to the
// wrong logs.
func TestAMutatingCallRetriesATransientFailure(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	c := &Client{
		BaseURL: srv.URL,
		HTTP:    srv.Client(),
		Retry:   fastPolicy(4),
	}

	if err := c.CreateTag(context.Background(), "rc-1.0", nil); err != nil {
		t.Fatalf("CreateTag gave up on a transient failure: %v", err)
	}
	if got := calls.Load(); got != 3 {
		t.Fatalf("want 3 attempts (two 503s then success), got %d", got)
	}
}

// THE BODY MUST BE REBUILT ON EVERY ATTEMPT, NOT REUSED.
//
// This is the trap client.go names in the comment above its own retry:
//
//	"Reusing one request works for a bodyless GET and breaks silently the day
//	 this grows a body, because a consumed body cannot be re-read."
//
// send() HAS a body. So a retry that hands the same *http.Request back to the
// transport sends the payload once and then sends NOTHING on every retry - and
// the failure is silent, because an empty body is a well-formed request. Nexus
// would answer 400 for a tag with no name, and the run would report a bad
// request rather than the transient it actually hit.
//
// The assertion is on what the SERVER received, not on how the client is
// written, so it survives a refactor that keeps the behaviour.
func TestEveryRetryAttemptCarriesTheBody(t *testing.T) {
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(b))
		if len(bodies) < 3 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	c := &Client{
		BaseURL: srv.URL,
		HTTP:    srv.Client(),
		Retry:   fastPolicy(4),
	}

	if err := c.CreateTag(context.Background(), "rc-1.0", nil); err != nil {
		t.Fatalf("CreateTag: %v", err)
	}
	if len(bodies) != 3 {
		t.Fatalf("want 3 attempts, got %d", len(bodies))
	}
	for i, b := range bodies {
		if b == "" {
			t.Errorf("attempt %d sent an EMPTY body - the reader was consumed by "+
				"an earlier attempt and not rebuilt", i+1)
			continue
		}
		if b != bodies[0] {
			t.Errorf("attempt %d sent a different body than attempt 1:\n  %q\n  %q",
				i+1, b, bodies[0])
		}
	}
}

// A REFUSAL IS NOT A TRANSIENT. It must not be retried.
//
// The negative control. Without it the first test passes just as well against
// a client that retries EVERYTHING, which would turn a 403 into four identical
// refusals and a four-times-longer wait for the same answer - and would hammer
// a server that is already saying no.
func TestARefusalIsNotRetried(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()

	c := &Client{
		BaseURL: srv.URL,
		HTTP:    srv.Client(),
		Retry:   fastPolicy(4),
	}

	if err := c.CreateTag(context.Background(), "rc-1.0", nil); err == nil {
		t.Fatal("a 403 must be an error")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("a 403 was retried %d times; a refusal is an answer, not a transient", got)
	}
}
