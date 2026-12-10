package main

import (
	"testing"
	"time"
)

// -RetryWait is tested through newClient, the path that actually ships.
//
// The previous test built a retry.Policy by hand WITHOUT a schedule, so it
// exercised doubling in isolation and passed while the flag was inert: Wait()
// prefers Schedule whenever it is non-empty, newClient always installs the
// default schedule, and the flag only set Base. A test that would pass with the
// behaviour removed, because it was.
func TestRetryWaitFlagReachesTheClient(t *testing.T) {
	c := commonFlags{retries: 4, retryWait: 2 * time.Second}
	client := newClient(c, "", "", startDebug(c))

	if len(client.Retry.Schedule) != 0 {
		t.Errorf("the default schedule survived -RetryWait: %v", client.Retry.Schedule)
	}
	if client.Retry.Base != 2*time.Second {
		t.Errorf("Base = %v, want 2s", client.Retry.Base)
	}

	// And it must actually double from there. Pin the jitter so the interval is
	// the full one.
	p := client.Retry
	p.SetJitterForTest(func() float64 { return 1.0 })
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

// Without the flag, the documented schedule is what ships.
func TestDefaultScheduleReachesTheClient(t *testing.T) {
	c := commonFlags{retries: 4}
	client := newClient(c, "", "", startDebug(c))

	want := []time.Duration{5 * time.Second, 15 * time.Second, 30 * time.Second}
	if len(client.Retry.Schedule) != len(want) {
		t.Fatalf("schedule = %v, want %v", client.Retry.Schedule, want)
	}
	for i, w := range want {
		if client.Retry.Schedule[i] != w {
			t.Errorf("schedule[%d] = %v, want %v", i, client.Retry.Schedule[i], w)
		}
	}
}

// The wait is never less than half the advertised interval.
//
// Full jitter meant "fifty seconds of patience" was an expected twenty-five and
// could be near zero - three retries inside a few milliseconds, which is not
// waiting at all. The old tests pinned jitter to 1.0 and so only ever saw the
// maximum.
func TestJitterNeverDropsBelowHalfTheInterval(t *testing.T) {
	c := commonFlags{retries: 4}
	p := newClient(c, "", "", startDebug(c)).Retry

	// The worst case the generator can produce.
	p.SetJitterForTest(func() float64 { return 0 })
	for n, full := range map[int]time.Duration{
		1: 5 * time.Second, 2: 15 * time.Second, 3: 30 * time.Second,
	} {
		got := p.Wait(n, nil)
		if got < full/2 {
			t.Errorf("Wait(%d) = %v with worst-case jitter, below half of %v", n, got, full)
		}
	}
}
