package retry

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func resp(code string, hdr map[string]string) *http.Response {
	r := &http.Response{
		Header: http.Header{},
		Body:   io.NopCloser(strings.NewReader("body")),
	}
	switch code {
	case "200":
		r.StatusCode = 200
	case "401":
		r.StatusCode = 401
	case "404":
		r.StatusCode = 404
	case "429":
		r.StatusCode = 429
	case "502":
		r.StatusCode = 502
	case "503":
		r.StatusCode = 503
	}
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	return r
}

func testPolicy(attempts int, slept *[]time.Duration) Policy {
	p := Default(attempts)
	p.sleep = func(d time.Duration) { *slept = append(*slept, d) }
	p.jitter = func() float64 { return 1.0 } // deterministic: full interval
	return p
}

func TestOnlyTransientFailuresRetry(t *testing.T) {
	for _, c := range []struct {
		what string
		r    *http.Response
		err  error
		want bool
	}{
		{"network error", nil, errors.New("connection reset"), true},
		{"502 from a load balancer", resp("502", nil), nil, true},
		{"503", resp("503", nil), nil, true},
		{"429 rate limited", resp("429", nil), nil, true},
		// The important negatives. Retrying a 401 wastes time, hides the real
		// answer, and can help lock an account out.
		{"401 rejected credential", resp("401", nil), nil, false},
		{"404 not found", resp("404", nil), nil, false},
		{"200 success", resp("200", nil), nil, false},
	} {
		if got := Retryable(c.r, c.err); got != c.want {
			t.Errorf("%s: Retryable = %v, want %v", c.what, got, c.want)
		}
	}
}

// The default schedule, and why it is what it is.
//
// What is being waited on is Nexus finishing somebody else's large transfer.
// That takes seconds to tens of seconds. Doubling from half a second spent
// every attempt inside the first two seconds and gave up before the server had
// any realistic chance to free up.
func TestDefaultScheduleIsSecondsNotMilliseconds(t *testing.T) {
	var slept []time.Duration
	p := testPolicy(4, &slept)
	// jitter is pinned to 1.0, so these are the full intervals
	for n, want := range map[int]time.Duration{
		1: 5 * time.Second,
		2: 15 * time.Second,
		3: 30 * time.Second,
	} {
		if got := p.Wait(n, nil); got != want {
			t.Errorf("Wait(%d) = %v, want %v", n, got, want)
		}
	}
	// Three waits before the fourth attempt: 5 + 15 + 30 = 50 seconds of
	// patience in total, which is the point.
	total := p.Wait(1, nil) + p.Wait(2, nil) + p.Wait(3, nil)
	if total != 50*time.Second {
		t.Errorf("total patience = %v, want 50s", total)
	}
}

// Past the end of the schedule the last value repeats, so raising -Retry buys
// more attempts rather than ever longer waits.
func TestScheduleRepeatsItsLastValue(t *testing.T) {
	var slept []time.Duration
	p := testPolicy(9, &slept)
	for _, n := range []int{4, 5, 8} {
		if got := p.Wait(n, nil); got != 30*time.Second {
			t.Errorf("Wait(%d) = %v, want the last entry 30s", n, got)
		}
	}
}

// With no schedule it still doubles from Base, which is what -RetryWait sets.
func TestExplicitBaseStillDoubles(t *testing.T) {
	p := Policy{Attempts: 4, Base: 2 * time.Second, Max: 30 * time.Second}
	p.jitter = func() float64 { return 1.0 }
	for n, want := range map[int]time.Duration{
		1: 2 * time.Second,
		2: 4 * time.Second,
		3: 8 * time.Second,
	} {
		if got := p.Wait(n, nil); got != want {
			t.Errorf("Wait(%d) = %v, want %v", n, got, want)
		}
	}
}

func TestBackoffIsCapped(t *testing.T) {
	var slept []time.Duration
	p := testPolicy(30, &slept)
	// Doubling for 30 attempts would reach days without a cap.
	if got := p.Wait(30, nil); got > p.Max {
		t.Errorf("Wait(30) = %v, exceeds Max %v", got, p.Max)
	}
	// And the cap applies to the schedule as well, not only to doubling.
	tight := testPolicy(4, &slept)
	tight.Max = 2 * time.Second
	if got := tight.Wait(3, nil); got != 2*time.Second {
		t.Errorf("schedule ignored the cap: %v", got)
	}
}

func TestRetryAfterIsHonouredAndCapped(t *testing.T) {
	var slept []time.Duration
	p := testPolicy(3, &slept)

	// A server saying how long to wait knows better than a local guess.
	if got := p.Wait(1, resp("429", map[string]string{"Retry-After": "5"})); got != 5*time.Second {
		t.Errorf("Retry-After 5 gave %v, want 5s", got)
	}
	// But a misconfigured proxy must not stall a build for an hour.
	if got := p.Wait(1, resp("503", map[string]string{"Retry-After": "3600"})); got != p.Max {
		t.Errorf("Retry-After 3600 gave %v, want the cap %v", got, p.Max)
	}
	// Garbage falls back to the normal schedule rather than being trusted.
	if got := p.Wait(1, resp("503", map[string]string{"Retry-After": "soon"})); got != 5*time.Second {
		t.Errorf("unparsable Retry-After gave %v", got)
	}
}

func TestDoStopsOnSuccess(t *testing.T) {
	var slept []time.Duration
	calls := 0
	_, err := Do(context.Background(), testPolicy(5, &slept), nil, "probe", func() (*http.Response, error) {
		calls++
		if calls < 3 {
			return resp("502", nil), nil
		}
		return resp("200", nil), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 3 {
		t.Errorf("sent %d times, want 3", calls)
	}
	if len(slept) != 2 {
		t.Errorf("slept %d times, want 2", len(slept))
	}
}

func TestDoDoesNotRetryAuthFailure(t *testing.T) {
	var slept []time.Duration
	calls := 0
	r, err := Do(context.Background(), testPolicy(5, &slept), nil, "probe", func() (*http.Response, error) {
		calls++
		return resp("401", nil), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Errorf("a 401 was sent %d times, want 1", calls)
	}
	if r.StatusCode != 401 {
		t.Errorf("status %d, want the real 401 handed back", r.StatusCode)
	}
	if len(slept) != 0 {
		t.Error("slept before giving up on a non-transient failure")
	}
}

func TestDoReturnsTheRealFailureAfterLastAttempt(t *testing.T) {
	var slept []time.Duration
	// The caller has to be able to report the actual status, not "gave up".
	r, err := Do(context.Background(), testPolicy(3, &slept), nil, "probe", func() (*http.Response, error) {
		return resp("503", nil), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if r == nil || r.StatusCode != 503 {
		t.Errorf("did not hand back the final response")
	}
}

func TestAttemptsOneMeansNoRetrying(t *testing.T) {
	var slept []time.Duration
	calls := 0
	if _, err := Do(context.Background(), testPolicy(1, &slept), nil, "probe", func() (*http.Response, error) {
		calls++
		return resp("502", nil), nil
	}); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Errorf("Attempts=1 sent %d times, want 1", calls)
	}
}

// bodyTracker records whether an abandoned response was closed.
type bodyTracker struct {
	io.Reader
	closed *bool
}

func (b bodyTracker) Close() error { *b.closed = true; return nil }

func TestAbandonedBodiesAreClosed(t *testing.T) {
	var slept []time.Duration
	closed := false
	calls := 0
	_, err := Do(context.Background(), testPolicy(2, &slept), nil, "probe", func() (*http.Response, error) {
		calls++
		r := resp("502", nil)
		if calls == 1 {
			r.Body = bodyTracker{Reader: strings.NewReader("x"), closed: &closed}
		}
		return r, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// Leaking these exhausts the connection pool, which turns an intermittent
	// fault into a permanent one.
	if !closed {
		t.Error("the abandoned response body was never closed")
	}
}

// A logger that records what it was told, to check the retry is announced.
type recorder struct{ lines []string }

func (r *recorder) D1(_ int, format string, a ...any) {
	r.lines = append(r.lines, format)
	_ = a
}

func TestRetryIsAnnouncedInDebug(t *testing.T) {
	var slept []time.Duration
	rec := &recorder{}
	calls := 0
	_, err := Do(context.Background(), testPolicy(3, &slept), rec, "asset lookup", func() (*http.Response, error) {
		calls++
		if calls == 1 {
			return resp("502", nil), nil
		}
		return resp("200", nil), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// A silent retry makes a slow run inexplicable.
	if len(rec.lines) == 0 {
		t.Error("the retry was not reported at debug level")
	}
}

// RFC 7231 DEFINES TWO FORMS OF Retry-After AND ONLY ONE WAS HANDLED.
//
// The HTTP-date form failed strconv.Atoi and fell through to the fixed backoff
// schedule, so a server asking for a specific wait was silently ignored while
// -AiHelp said "Retry-After is honoured" without qualification. Nexus sends the
// numeric form, which is why it never bit - a proxy or load balancer in front
// of it is under no such obligation.
func TestRetryAfterAcceptsBothFormsRFC7231Defines(t *testing.T) {
	now := time.Date(2026, 10, 21, 7, 0, 0, 0, time.UTC)

	for _, c := range []struct {
		name   string
		header string
		want   time.Duration
		ok     bool
	}{
		{"numeric seconds", "30", 30 * time.Second, true},
		{"numeric zero", "0", 0, true},
		{"http-date in the future", "Wed, 21 Oct 2026 07:28:00 GMT", 28 * time.Minute, true},
		// A date already past means "now", not a negative wait - a negative
		// duration would skip the backoff entirely.
		{"http-date in the past", "Wed, 21 Oct 2026 06:00:00 GMT", 0, true},
		{"empty", "", 0, false},
		{"nonsense", "soon please", 0, false},
		{"negative seconds", "-5", 0, false},
	} {
		got, ok := parseRetryAfter(c.header, now)
		if ok != c.ok {
			t.Errorf("%s: parsed=%v, want %v", c.name, ok, c.ok)
			continue
		}
		if ok && got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

// A server-requested wait is still capped. Honouring an hour-long Retry-After
// literally would hang a build with no way to tell it apart from a stall.
func TestAServerRequestedWaitIsStillCapped(t *testing.T) {
	p := Policy{Max: 30 * time.Second}
	if got := p.WaitAfter(1, "3600"); got != p.Max {
		t.Errorf("a 3600s Retry-After produced %v, want the %v cap", got, p.Max)
	}
	if got := p.WaitAfter(1, "Wed, 21 Oct 2099 07:28:00 GMT"); got != p.Max {
		t.Errorf("a far-future Retry-After date produced %v, want the %v cap", got, p.Max)
	}
}
