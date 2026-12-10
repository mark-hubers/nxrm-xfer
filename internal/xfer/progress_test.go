package xfer

import (
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// safeBuf is an io.Writer the test can read while the writer goroutine is
// still running. Without the mutex the -race detector flags every one of
// these tests, which would make the suite useless for the thing it is meant
// to prove.
type safeBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *safeBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *safeBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type lines struct {
	mu sync.Mutex
	l  []string
}

func (r *lines) add(s string) { r.mu.Lock(); r.l = append(r.l, s); r.mu.Unlock() }
func (r *lines) all() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.l...)
}

// SLOW IS NOT STALLED. This is the test the whole design exists for.
//
// The old behaviour was http.Client{Timeout: 5 * time.Minute} -- a deadline on
// the whole request, which kills a healthy transfer of a large artifact over a
// slow link at exactly five minutes and cannot tell it from a dead socket.
//
// Here bytes arrive steadily but SLOWLY, well past the stall window in total
// elapsed time. Nothing may be reported as stalled: movement is the test, not
// the clock. If this ever fails, the tool has gone back to punishing big files.
func TestASlowButMovingTransferIsNeverStalled(t *testing.T) {
	var dst safeBuf
	p := newProgressWriter(&dst, 0, "test", time.Hour, 60*time.Millisecond, nil)
	defer p.Close()

	// Ten writes, 30ms apart: 300ms total, five times the 60ms stall window,
	// but never 60ms without a byte.
	for i := 0; i < 10; i++ {
		if _, err := p.Write([]byte("x")); err != nil {
			t.Fatalf("write: %v", err)
		}
		if p.Stalled(60 * time.Millisecond) {
			t.Fatalf("declared stalled after write %d while bytes were still arriving", i)
		}
		time.Sleep(30 * time.Millisecond)
	}
	if got := p.Moved(); got != 10 {
		t.Errorf("moved %d bytes, want 10", got)
	}
}

// A GENUINELY STOPPED TRANSFER IS CAUGHT. The negative control.
//
// Without this, the test above passes just as well against a detector that
// never fires at all -- which would be strictly worse than the timeout it
// replaced, because a wedged socket would then hang forever.
func TestAStoppedTransferIsDetected(t *testing.T) {
	var dst safeBuf
	p := newProgressWriter(&dst, 0, "test", time.Hour, 40*time.Millisecond, nil)
	defer p.Close()

	if _, err := p.Write([]byte("hello")); err != nil {
		t.Fatalf("write: %v", err)
	}
	if p.Stalled(40 * time.Millisecond) {
		t.Fatal("stalled immediately after a write")
	}
	time.Sleep(90 * time.Millisecond)
	if !p.Stalled(40 * time.Millisecond) {
		t.Error("bytes stopped for more than twice the window and it was not detected")
	}
}

// The progress line reports what actually ARRIVED, and stays a plain line.
//
// Carriage returns and spinners are checked for explicitly: this output lands
// in Jenkins and GitHub Actions logs, where in-place redrawing becomes
// thousands of unreadable fragments rather than one readable line a minute.
func TestTheProgressLineIsPlainAndCountsArrivedBytes(t *testing.T) {
	var dst safeBuf
	var got lines
	p := newProgressWriter(&dst, 1000, "uploading thing.tar.gz",
		20*time.Millisecond, time.Hour, got.add)

	if _, err := p.Write(make([]byte, 250)); err != nil {
		t.Fatalf("write: %v", err)
	}
	time.Sleep(70 * time.Millisecond)
	p.Close()

	all := got.all()
	if len(all) == 0 {
		t.Fatal("no progress line was reported")
	}
	line := all[0]
	for _, want := range []string{"uploading thing.tar.gz", "25%"} {
		if !strings.Contains(line, want) {
			t.Errorf("line missing %q: %s", want, line)
		}
	}
	if strings.ContainsAny(line, "\r\n") {
		t.Errorf("progress line contains a carriage return or newline, which "+
			"turns a CI log into fragments: %q", line)
	}
}

// With no total, no percentage is invented.
//
// A pull whose asset size the server did not report must not print "100%" or
// "NaN%". Saying only what is known is the same discipline the transfer
// verdicts already follow.
func TestAnUnknownTotalPrintsNoPercentage(t *testing.T) {
	var dst safeBuf
	var got lines
	p := newProgressWriter(&dst, 0, "pulling", 20*time.Millisecond, time.Hour, got.add)
	if _, err := p.Write(make([]byte, 100)); err != nil {
		t.Fatalf("write: %v", err)
	}
	time.Sleep(70 * time.Millisecond)
	p.Close()

	all := got.all()
	if len(all) == 0 {
		t.Fatal("no progress line was reported")
	}
	if strings.Contains(all[0], "%") {
		t.Errorf("invented a percentage with no known total: %s", all[0])
	}
}

// -Quiet silences the LINE and keeps the DETECTOR.
//
// Reporting is a display choice; stall detection is a safety property. A quiet
// run that hangs forever would be the worst outcome of the two, so the nil
// reporter must not disable the counting.
func TestQuietKeepsStallDetection(t *testing.T) {
	var dst safeBuf
	p := newProgressWriter(&dst, 0, "test", 10*time.Millisecond, 30*time.Millisecond, nil)
	defer p.Close()

	if _, err := p.Write([]byte("a")); err != nil {
		t.Fatalf("write: %v", err)
	}
	time.Sleep(70 * time.Millisecond)
	if !p.Stalled(30 * time.Millisecond) {
		t.Error("a quiet transfer stopped moving and nothing noticed")
	}
}

// Close must be safe while the ticker is mid-flight, and must not report
// after the caller has moved on to its own output.
func TestCloseIsSafeAndStopsReporting(t *testing.T) {
	var dst safeBuf
	var got lines
	p := newProgressWriter(&dst, 0, "test", 5*time.Millisecond, time.Hour, got.add)
	if _, err := p.Write([]byte("a")); err != nil {
		t.Fatalf("write: %v", err)
	}
	time.Sleep(20 * time.Millisecond)
	p.Close()

	after := len(got.all())
	time.Sleep(40 * time.Millisecond)
	if now := len(got.all()); now != after {
		t.Errorf("reported %d more lines after Close", now-after)
	}
}

// A BLOCKED READ IS BROKEN FROM OUTSIDE. This is the case the design exists
// for, and the one a naive implementation misses completely.
//
// A hung transfer is stuck inside Read, waiting on a socket that will never
// speak again. Checking for a stall BETWEEN chunks cannot help: the code after
// the Read never runs. Only something outside the copy can end it.
//
// Here the reader blocks forever. The watcher must notice movement stopped,
// fire onStall, and free the copy - the test fails by TIMING OUT if it does
// not, which is exactly the failure being prevented.
func TestABlockedReadIsAbortedByTheWatcher(t *testing.T) {
	blocked := make(chan struct{})
	defer close(blocked)

	var dst safeBuf
	fired := make(chan struct{})
	p := newWatchedWriter(&dst, 0, "test", time.Hour, 50*time.Millisecond, nil,
		func() { close(fired) })
	defer p.Close()

	// A reader that yields a little and then blocks, the way a socket does
	// when the far end stops without closing.
	r, w := io.Pipe()
	go func() {
		_, _ = w.Write([]byte("some bytes"))
		<-blocked // never written to again, never closed
	}()

	copyDone := make(chan error, 1)
	go func() {
		_, err := io.Copy(p, r)
		copyDone <- err
	}()

	select {
	case <-fired:
	case <-time.After(3 * time.Second):
		t.Fatal("the watcher never fired on a permanently blocked read - a hung " +
			"transfer would hang forever, which is the whole bug")
	}
	if !p.FiredStall() {
		t.Error("FiredStall() is false after the stall fired; a caller cannot " +
			"tell a stall from an ordinary cancellation")
	}

	// Free the copy so the test does not leak the goroutine.
	_ = r.CloseWithError(io.ErrUnexpectedEOF)
	select {
	case <-copyDone:
	case <-time.After(2 * time.Second):
		t.Error("io.Copy did not unwind after the reader was closed")
	}
}

// onStall fires ONCE, however long the cancellation takes to land.
//
// Without the CompareAndSwap the watcher keeps ticking while the transfer
// unwinds and cancels repeatedly - harmless for a context, but it would also
// report the stall line several times, and a build log that says the same
// alarming thing four times reads as four problems.
func TestStallFiresExactlyOnce(t *testing.T) {
	var dst safeBuf
	var n atomic.Int32
	p := newWatchedWriter(&dst, 0, "test", time.Hour, 20*time.Millisecond, nil,
		func() { n.Add(1) })
	defer p.Close()

	if _, err := p.Write([]byte("a")); err != nil {
		t.Fatalf("write: %v", err)
	}
	time.Sleep(200 * time.Millisecond) // many ticks past the stall window
	if got := n.Load(); got != 1 {
		t.Errorf("onStall fired %d times, want exactly 1", got)
	}
}

// A SHORT WRITE COUNTS WHAT ARRIVED, NOT WHAT WAS OFFERED.
//
// FOUND BY MUTATION TESTING, 2026-08-29. Changing p.moved.Add(int64(n)) to
// int64(len(b)) passed every other test in this file, because they all write
// to a buffer that accepts everything -- so n and len(b) are always equal and
// the distinction is invisible.
//
// It matters twice over. Overstating progress is the smaller half; the real
// damage is that a short write would reset the stall clock on bytes that never
// landed, so a connection accepting nothing while the writer kept offering
// would look healthy forever. That is precisely the hang this detector exists
// to catch.
func TestAShortWriteCountsOnlyWhatArrived(t *testing.T) {
	p := newProgressWriter(shortWriter{}, 0, "test", time.Hour, time.Hour, nil)
	defer p.Close()

	n, err := p.Write(make([]byte, 100))
	if err != nil {
		t.Fatalf("write: %v", err)
	}
	if n != 10 {
		t.Fatalf("the underlying writer took %d bytes, want 10", n)
	}
	if got := p.Moved(); got != 10 {
		t.Errorf("counted %d bytes as moved when only 10 arrived. Progress would\n"+
			"overstate, and worse, the stall clock would reset on bytes that\n"+
			"never landed - a socket accepting nothing would look healthy.", got)
	}
}

// shortWriter accepts only the first 10 bytes of any write, the way a real
// socket does under pressure.
type shortWriter struct{}

func (shortWriter) Write(b []byte) (int, error) {
	if len(b) > 10 {
		return 10, nil
	}
	return len(b), nil
}

// With stall detection DISABLED (-StallTimeout 0 maps to a negative
// stallAfter), the progress line must never claim "NO DATA". Before the
// guard, Stalled(negative/2) == Stalled(0) was true on every tick, so a
// perfectly healthy transfer printed "moved, NO DATA for ..." on every
// progress line - found by a cold external review reading progress.go, and
// confirmed here: the fatal path had the stallAfter > 0 guard, the display
// line did not.
func TestDisabledStallDetectionNeverPrintsNoData(t *testing.T) {
	var dst safeBuf
	p := newProgressWriter(&dst, 100, "test", time.Hour, -1, nil)
	defer p.Close()

	if _, err := p.Write([]byte("some bytes")); err != nil {
		t.Fatal(err)
	}
	// Force the last-byte timestamp far into the past, DETERMINISTICALLY.
	// The first version of this test called line() nanoseconds after the
	// write and raced the clock: time.Since could be exactly zero at that
	// instant, so the unguarded code sometimes took the healthy branch and
	// the mutation check passed vacuously - two runs in a row, before a
	// panic probe showed the branch genuinely fires. In any real transfer
	// Since is always positive, so the bug was real while the test flaked.
	p.lastAt.Store(time.Now().Add(-time.Hour).UnixNano())
	got := p.line(-1)
	if strings.Contains(got, "NO DATA") {
		t.Errorf("stall detection is off, yet the line claims a stall: %q", got)
	}
}

// The writer passes bytes through unchanged. Counting must not corrupt.
func TestBytesPassThroughUnchanged(t *testing.T) {
	var dst safeBuf
	p := newProgressWriter(&dst, 0, "test", time.Hour, time.Hour, nil)
	defer p.Close()

	want := "the bytes that went in are the bytes that come out"
	if _, err := io.Copy(p, strings.NewReader(want)); err != nil {
		t.Fatalf("copy: %v", err)
	}
	if got := dst.String(); got != want {
		t.Errorf("corrupted the stream:\n got %q\nwant %q", got, want)
	}
}
