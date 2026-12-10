package xfer

import (
	"fmt"
	"io"
	"sync/atomic"
	"time"

	"github.com/mark-hubers/nxrm-xfer/internal/human"
)

// WHY THIS EXISTS, AND WHY IT IS NOT A TIMEOUT ON THE CLOCK
//
// The HTTP client used to carry Timeout: 5 * time.Minute -- a deadline on the
// WHOLE request. That cannot tell a healthy twelve-minute upload of a 4 GB
// artifact from a socket that died in the first second: both are killed at
// exactly five minutes. For a tool whose stated job is large artifacts over a
// VPN, the safety net was cutting the rope.
//
// Scaling that deadline by file size is the obvious fix and it is the wrong
// one. It requires guessing bandwidth, and the same binary runs on a laptop
// VPN, a CI runner on the LAN, and a Jenkins box - speeds that differ by two
// orders of magnitude. Guess generously and real hangs go unnoticed; guess
// tightly and slow-but-alive transfers die.
//
// So the rule is about MOVEMENT, not elapsed time: bytes advancing means
// healthy, however slowly. Bytes not advancing for stallAfter means stalled,
// however early. No bandwidth assumption, one rule for every file size.
//
// The counter that decides this is also what feeds the progress line, which
// is why the two arrived together: "is it hung?" and "is it still going?" are
// the same question asked by a person and by a timeout.

// progressWriter counts bytes as they pass, reports every tick, and fails the
// transfer when movement stops.
//
// It wraps the DESTINATION of a copy, not the source, so the count is bytes
// that actually arrived rather than bytes optimistically read.
type progressWriter struct {
	w     io.Writer
	total int64 // 0 when unknown; the line then omits the percentage
	label string

	moved   atomic.Int64
	lastAt  atomic.Int64 // unix nano of the last byte
	started time.Time

	report func(string) // where a progress line goes; nil disables reporting

	// onStall breaks the transfer from OUTSIDE the copy loop, and that is the
	// only thing that can.
	//
	// A hung transfer is blocked inside Read, waiting on a socket that will
	// never speak again. Code after the Read cannot notice, because it never
	// runs. Checking between chunks catches a slow peer and misses the exact
	// case this exists for.
	//
	// So the watcher cancels the request context instead. The blocked Read
	// returns an error, io.Copy unwinds, and the caller reports a stall with
	// its own error - rather than a goroutine tearing down a transfer that
	// then has no error attached to it.
	onStall func()
	fired   atomic.Bool

	stop chan struct{}
	done chan struct{}
}

// newProgressWriter starts the reporter. Call Close when the copy finishes.
//
// tick is how often a line is printed, stallAfter how long without a single
// byte counts as stalled. A nil report function disables the line but keeps
// the stall detection, which is what -Quiet wants: silence is a display
// choice, not a safety one.
func newProgressWriter(w io.Writer, total int64, label string,
	tick, stallAfter time.Duration, report func(string)) *progressWriter {
	return newWatchedWriter(w, total, label, tick, stallAfter, report, nil)
}

// newWatchedWriter is newProgressWriter plus onStall, called once when
// movement stops for longer than stallAfter. Pass a context cancel here.
func newWatchedWriter(w io.Writer, total int64, label string,
	tick, stallAfter time.Duration, report func(string), onStall func()) *progressWriter {

	p := &progressWriter{
		w: w, total: total, label: label,
		started: time.Now(),
		report:  report,
		onStall: onStall,
		stop:    make(chan struct{}),
		done:    make(chan struct{}),
	}
	p.lastAt.Store(time.Now().UnixNano())

	// The watcher cannot notice a stall later than it looks. Ticking once per
	// stall window would take up to twice the window to react; half is the
	// cheapest rate that keeps the reaction inside it.
	watchEvery := tick
	if stallAfter > 0 && stallAfter/2 < watchEvery {
		watchEvery = stallAfter / 2
	}
	if watchEvery <= 0 {
		watchEvery = time.Second
	}

	go p.watch(watchEvery, tick, stallAfter)
	return p
}

func (p *progressWriter) Write(b []byte) (int, error) {
	n, err := p.w.Write(b)
	if n > 0 {
		p.moved.Add(int64(n))
		p.lastAt.Store(time.Now().UnixNano())
	}
	return n, err
}

// Stalled reports whether movement stopped for longer than stallAfter.
//
// Checked by the copy loop rather than acted on by the watcher: a goroutine
// cannot safely abort someone else's io.Copy, and a transfer that is torn
// down from the outside leaves a half-written file with no error attached.
func (p *progressWriter) Stalled(stallAfter time.Duration) bool {
	last := time.Unix(0, p.lastAt.Load())
	return time.Since(last) > stallAfter
}

// Moved is how many bytes actually arrived.
func (p *progressWriter) Moved() int64 { return p.moved.Load() }

// Close stops the reporter and waits for it, so no line can be printed after
// the caller has moved on to its own output.
func (p *progressWriter) Close() {
	close(p.stop)
	<-p.done
}

// watch ticks at watchEvery, reports every reportEvery, and fires onStall once.
//
// It runs even with no reporter: silence is a display choice, stall detection
// is a safety property, and -Quiet must not turn a hang into a hang forever.
func (p *progressWriter) watch(watchEvery, reportEvery time.Duration, stallAfter time.Duration) {
	defer close(p.done)

	t := time.NewTicker(watchEvery)
	defer t.Stop()
	lastReport := time.Now()

	for {
		select {
		case <-p.stop:
			return
		case <-t.C:
			if stallAfter > 0 && p.onStall != nil && p.Stalled(stallAfter) {
				// CompareAndSwap so a slow cancel cannot fire twice, and so
				// the reason reported to the user is the first one observed.
				if p.fired.CompareAndSwap(false, true) {
					if p.report != nil {
						p.report(p.line(stallAfter))
					}
					p.onStall()
				}
				return
			}
			if p.report != nil && time.Since(lastReport) >= reportEvery {
				p.report(p.line(stallAfter))
				lastReport = time.Now()
			}
		}
	}
}

// FiredStall reports whether this writer aborted the transfer.
//
// The caller needs it to tell a stall apart from an ordinary cancellation:
// both surface as "context canceled" from io.Copy, and only one of them is
// worth telling somebody about.
func (p *progressWriter) FiredStall() bool { return p.fired.Load() }

// line is one plain line of text. Never a spinner and never a carriage
// return: this output lands in Jenkins and GitHub Actions logs, where
// in-place redrawing turns into thousands of unreadable fragments. One line a
// minute is also what keeps a CI job that kills on silence alive.
func (p *progressWriter) line(stallAfter time.Duration) string {
	moved := p.moved.Load()
	elapsed := time.Since(p.started).Round(time.Second)

	rate := ""
	if s := elapsed.Seconds(); s > 0 {
		rate = fmt.Sprintf(", %s/s", human.Size(int64(float64(moved)/s)))
	}

	// A stall is announced BEFORE it is fatal, so somebody watching a build
	// log learns the transfer is in trouble while it is still recoverable,
	// rather than only from the error after the fact.
	if stallAfter > 0 && p.Stalled(stallAfter/2) {
		return fmt.Sprintf("   %s: %s moved, NO DATA for %s (%s elapsed)",
			p.label, human.Size(moved),
			time.Since(time.Unix(0, p.lastAt.Load())).Round(time.Second), elapsed)
	}

	if p.total > 0 {
		return fmt.Sprintf("   %s: %s of %s (%d%%)%s, %s elapsed",
			p.label, human.Size(moved), human.Size(p.total),
			moved*100/p.total, rate, elapsed)
	}
	return fmt.Sprintf("   %s: %s moved%s, %s elapsed",
		p.label, human.Size(moved), rate, elapsed)
}

// errStalled is returned when movement stops for longer than allowed. It says
// how much arrived, because "it stalled" and "it stalled after 3 of 4 GB" send
// a person to different places.
type errStalled struct {
	label  string
	moved  int64
	total  int64
	idle   time.Duration
	source string
}

func (e *errStalled) Error() string {
	where := human.Size(e.moved)
	if e.total > 0 {
		where = fmt.Sprintf("%s of %s", human.Size(e.moved), human.Size(e.total))
	}
	return fmt.Sprintf("%s stalled: no data for %s after %s. %s",
		e.label, e.idle.Round(time.Second), where, e.source)
}
