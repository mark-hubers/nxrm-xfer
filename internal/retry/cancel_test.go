package retry

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"
)

// Cancellation actually cuts a wait short.
//
// This is the point of threading a context at all. Before it, an interrupt
// during a 30 second backoff did nothing until the wait ended - and on a push
// that meant the whole 50 second schedule had to run out before the process
// noticed it was asked to stop, which reads as a hang.
func TestCancelledContextCutsTheWaitShort(t *testing.T) {
	p := Default(4) // 5s, 15s, 30s - a long time to wait for a test

	ctx, cancel := context.WithCancel(context.Background())
	// Cancel while the first backoff is in progress.
	go func() {
		time.Sleep(50 * time.Millisecond)
		cancel()
	}()

	start := time.Now()
	_, err := Do(ctx, p, nil, "probe", func() (*http.Response, error) {
		return nil, errors.New("connection reset")
	})
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("a cancelled run returned no error")
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error is %v, want it to wrap context.Canceled", err)
	}
	// The first wait is five seconds. Anything close to that means the
	// cancellation was ignored.
	if elapsed > 2*time.Second {
		t.Errorf("took %v to notice cancellation - the wait was not interruptible", elapsed)
	}
}

// An already-cancelled context does not even start a wait.
func TestAlreadyCancelledDoesNotWait(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	p := Default(3)
	start := time.Now()
	_, err := Do(ctx, p, nil, "probe", func() (*http.Response, error) {
		return nil, errors.New("connection reset")
	})
	if err == nil {
		t.Fatal("no error")
	}
	if time.Since(start) > time.Second {
		t.Error("waited despite an already-cancelled context")
	}
}

// The positive control: without cancellation the retries still happen. A
// cancellation check that also breaks the normal path is not a fix.
func TestUncancelledRunStillRetries(t *testing.T) {
	var slept []time.Duration
	p := testPolicy(3, &slept)

	calls := 0
	_, err := Do(context.Background(), p, nil, "probe", func() (*http.Response, error) {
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
		t.Errorf("sent %d times, want 3 - retrying broke", calls)
	}
	if len(slept) != 2 {
		t.Errorf("waited %d times, want 2", len(slept))
	}
}
