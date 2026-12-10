// Package retry re-issues a request that failed for a reason worth trying
// again.
//
// # WHAT IS AND IS NOT WORTH RETRYING
//
// A build box on a corporate network sees failures a laptop never does: a load
// balancer returning 502 while a node cycles, a proxy dropping a connection, a
// brief DNS hiccup. Those are transient and a second attempt usually succeeds.
//
// A 401 or a 404 is not transient. Retrying it wastes time, hides the real
// answer behind a delay, and in the 401 case can contribute to locking an
// account out. So the rule is narrow on purpose:
//
//	retry      network errors, 429, and 5xx
//	do not     every other status, including all other 4xx
//
// # THE BODY PROBLEM
//
// An upload streams its body, and a stream cannot be replayed. So the caller
// passes a function that builds a FRESH request each time rather than a request
// to repeat. That is why this takes a constructor and not a *http.Request.
package retry

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net"
	"net/http"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// defaultFirstWait is the first pause, and the base for doubling when an
// explicit schedule is not in use.
const defaultFirstWait = 5 * time.Second

// Policy controls how hard to try.
type Policy struct {
	// Attempts is the TOTAL number of tries, not the number of retries. 1 means
	// no retrying at all, which is the honest way to spell "off".
	Attempts int

	// Base is the first backoff. Used for doubling when Schedule is empty.
	Base time.Duration

	// Schedule is an explicit list of waits, used in order.
	//
	// WHY A SCHEDULE RATHER THAN DOUBLING FROM A SMALL NUMBER
	//
	// What is actually being waited on is Nexus finishing somebody else's
	// large upload or download. That takes seconds to tens of seconds, not
	// milliseconds. Doubling from half a second spent all three attempts
	// inside the first two seconds and gave up before the server had any
	// realistic chance to free up.
	//
	// Past the end of the list the final value repeats, so raising -Retry
	// does not produce ever longer waits.
	Schedule []time.Duration

	// Max caps a single wait, so a long Retry-After cannot stall a job for an
	// unbounded time.
	Max time.Duration

	// Notify, when set, hears about each retry of a request that never
	// connected: why, and the wait before the next try. Only those, because
	// they are the ones that look like a hang - a dial to a host that drops
	// packets is silent for the whole connect timeout, every attempt - and
	// because a 502 retried under -Concurrency would print once per file.
	// The caller owns throttling and -Quiet.
	Notify func(why string, wait time.Duration, next, total int)

	// sleep and jitter are replaceable so tests do not have to wait.
	sleep  func(time.Duration)
	jitter func() float64
}

// Announce passes a retry to Notify when err means no connection was made.
// Exported for the upload loop, which keeps its own retry.
func (p Policy) Announce(err error, wait time.Duration, next, total int) {
	if p.Notify == nil {
		return
	}
	if why, ok := NoConnection(err); ok {
		p.Notify(why, wait, next, total)
	}
}

// NoConnection reports whether err means no connection was ever made, and
// says why in a few words that name what did not answer.
//
// The address is the one dialled. Through a proxy that is the PROXY, not
// Nexus, which is the point: "127.0.0.1:1080 refused the connection" says
// the tunnel is down, where "could not reach Nexus" sends a person to check
// the wrong machine.
func NoConnection(err error) (string, bool) {
	var dns *net.DNSError
	if errors.As(err, &dns) {
		if dns.IsNotFound {
			return "cannot find host " + dns.Name, true
		}
		return "cannot look up host " + dns.Name, true
	}
	op := connectError(err)
	if op == nil {
		return "", false
	}
	addr := addrOr(op.Addr, "the server")
	if op.Op == socksConnect {
		return "the proxy at " + addrOr(op.Source, "the proxy") + " could not reach " +
			addr + " (" + socksReason(op.Err) + ")", true
	}
	switch {
	case op.Timeout():
		return "no answer from " + addr, true
	case errors.Is(err, syscall.ECONNREFUSED), errors.Is(err, wsaeconnrefused):
		return addr + " refused the connection", true
	default:
		return "could not connect to " + addr, true
	}
}

// wsaeconnrefused is how Windows reports a refused connection. Go's
// syscall.ECONNREFUSED there is an invented number nothing ever returns, and
// Errno.Is does not map the two. Unix errno values never reach this number.
const wsaeconnrefused = syscall.Errno(10061)

// socksConnect is the Op net/http gives a SOCKS proxy that answered but
// could not get through: the tunnel is up, the far end cannot reach Nexus.
const socksConnect = "socks connect"

// connectError finds the step inside err that never connected: the dial, or
// the SOCKS handshake. Through a proxy neither is on top: net/http wraps a
// dead proxy as "proxyconnect tcp: dial tcp 127.0.0.1:1080: ...", an OpError
// holding the dial's OpError, and stopping at the first one missed every
// dead proxy.
func connectError(err error) *net.OpError {
	var op *net.OpError
	for errors.As(err, &op) {
		switch op.Op {
		case "dial":
			return op
		case socksConnect:
			if inner := connectError(op.Err); inner != nil {
				return inner
			}
			return op
		}
		err = op.Err
	}
	return nil
}

// socksReason is the proxy's reply. Go prefixes every one with "unknown
// error", which it is not: "host unreachable" is the proxy saying exactly why.
//
// An ssh -D tunnel sends no reply at all. Measured through one: when its far
// end cannot connect, it closes, and Go reports a bare EOF.
func socksReason(err error) string {
	if err == nil || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return "it closed the connection"
	}
	return strings.TrimPrefix(err.Error(), "unknown error ")
}

func addrOr(a net.Addr, fallback string) string {
	if a == nil {
		return fallback
	}
	return a.String()
}

// noAnswerAttempts is how many tries a connect that got no answer gets,
// whatever -Retry says.
//
// The retry schedule is for a server that is busy or restarting, and a
// refused connection fails in milliseconds, so waiting through it is cheap.
// A connect that times out is a network that cannot get there: no route, the
// VPN down, a tunnel whose far end cannot reach Nexus. A second try covers a
// blip. A third and fourth hit the same wall and cost another 50 seconds.
const noAnswerAttempts = 2

// NoAnswer reports whether err is a connect that got no answer: a dial that
// timed out, or a SOCKS proxy that could not get through. A proxy reporting
// "connection refused" is Nexus refusing behind the tunnel, which may be a
// restart, so it keeps the full schedule.
func NoAnswer(err error) bool {
	op := connectError(err)
	switch {
	case op == nil:
		return false
	case op.Op == socksConnect:
		return socksReason(op.Err) != "connection refused"
	default:
		return op.Timeout()
	}
}

// ThroughProxy reports whether err is a SOCKS proxy that answered but could
// not reach the server. The fix is at the far end of the tunnel, not here.
func ThroughProxy(err error) bool {
	op := connectError(err)
	return op != nil && op.Op == socksConnect
}

// AttemptsFor is the total number of tries err allows: Attempts, or fewer
// for a connect that got no answer.
func (p Policy) AttemptsFor(err error) int {
	n := max(p.Attempts, 1)
	if n > noAnswerAttempts && NoAnswer(err) {
		return noAnswerAttempts
	}
	return n
}

// HostNotFound reports whether err is a name the resolver says does not
// exist. Retrying that spends the whole schedule to get the same answer.
//
// The cost: a VPN whose split DNS comes up during the retry window is no
// longer waited for. That is rare, and the error names the host to check.
// A resolver that timed out or failed is NOT this, and stays retryable.
func HostNotFound(err error) bool {
	var dns *net.DNSError
	return errors.As(err, &dns) && dns.IsNotFound
}

// Default is what the commands use when nothing is specified.
func Default(attempts int) Policy {
	if attempts < 1 {
		attempts = 1
	}
	return Policy{
		Attempts: attempts,
		Base:     defaultFirstWait,
		Max:      30 * time.Second,
		Schedule: []time.Duration{
			5 * time.Second, 15 * time.Second, 30 * time.Second,
		},
	}
}

// Pause is the interruptible wait, exported for the upload loop - which used
// a bare select instead, so the two retry paths waited differently: this one
// stops its timer and honours an already-cancelled context.
func (p Policy) Pause(ctx context.Context, d time.Duration) error {
	return p.pause(ctx, d)
}

// pause waits, unless the context is cancelled first.
//
// A plain time.Sleep here meant Ctrl-C did nothing until the wait ended. On a
// push that is the whole 50 second schedule before the process notices it was
// asked to stop, which reads as a hang.
//
// The test seam is kept: p.sleep replaces the wait entirely so tests do not
// spend real time, and it still honours an already-cancelled context so the
// cancellation path is testable too.
func (p Policy) pause(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if p.sleep != nil {
		p.sleep(d)
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p Policy) jitterer() func() float64 {
	if p.jitter != nil {
		return p.jitter
	}
	return rand.Float64
}

// Retryable reports whether this outcome is worth another attempt.
func Retryable(resp *http.Response, err error) bool {
	if err != nil {
		// A caller that KNOWS this cannot succeed has said so.
		if IsFatal(err) {
			return false
		}
		// Otherwise a transport error is a connection that never completed.
		// Nothing was read, so nothing is half-done.
		return true
	}
	if resp == nil {
		return false
	}
	return TransientStatus(resp.StatusCode)
}

// TransientStatus is THE rule for which HTTP statuses are worth retrying:
// 429, any 5xx, and 0 for "no response at all".
//
// Exported because the upload loop in xfer keeps its own retry (a streaming
// body cannot be replayed through Do) and used to carry its own copy of this
// rule. Two copies of one rule is how adding a status to one of them breaks
// the other silently.
func TransientStatus(status int) bool {
	return status == 0 || status == http.StatusTooManyRequests || status >= 500
}

// Wait computes the pause before attempt n, where n counts from 1.
//
// Retry-After is honoured when the server sends it, because a server saying how
// long to wait knows better than any local guess. It is still capped by Max: a
// misconfigured proxy sending an enormous value should not hang a build.
//
// Otherwise the backoff doubles and carries jitter. Jitter matters when a
// pipeline fans out - without it every parallel worker retries at the same
// instant and rebuilds the same spike that caused the failure.
func (p Policy) Wait(n int, resp *http.Response) time.Duration {
	if resp != nil {
		return p.WaitAfter(n, resp.Header.Get("Retry-After"))
	}
	return p.WaitAfter(n, "")
}

// WaitAfter is Wait for callers that hold the Retry-After value rather than a
// response. The upload loop used to BUILD a fake http.Response around the
// header string just to reach Wait, which is the tell that the seam was in the
// wrong place.
func (p Policy) WaitAfter(n int, retryAfter string) time.Duration {
	if d, ok := parseRetryAfter(retryAfter, time.Now()); ok {
		if d > p.Max {
			return p.Max
		}
		return d
	}
	var d time.Duration
	if len(p.Schedule) > 0 {
		// Past the end, the last entry repeats.
		if n <= len(p.Schedule) {
			d = p.Schedule[n-1]
		} else {
			d = p.Schedule[len(p.Schedule)-1]
		}
	} else {
		d = p.Base
		for i := 1; i < n; i++ {
			d *= 2
			if d > p.Max {
				d = p.Max
				break
			}
		}
	}
	if d > p.Max {
		d = p.Max
	}
	// Jitter over the SECOND HALF of the interval.
	//
	// Full jitter - multiplying by rand[0,1) - meant the documented "fifty
	// seconds of patience" was really an expected twenty-five, and could be
	// close to zero: three retries inside a few milliseconds, which is not
	// waiting at all. Half the interval is fixed, so the wait is always at
	// least half of what is advertised, and the other half is spread so
	// parallel workers do not retry in lockstep.
	j := d/2 + time.Duration(p.jitterer()()*float64(d)/2)
	if j > p.Max {
		j = p.Max
	}
	return j
}

// Logger is the subset of the debug writer this package needs. Declared here so
// retry does not depend on the debug package, and so a caller may pass nil.
type Logger interface {
	D1(indent int, format string, a ...any)
}

// Do runs build/send until it succeeds, runs out of attempts, or fails for a
// reason not worth retrying.
//
// The caller owns the returned response body. Bodies from ABANDONED attempts
// are drained and closed here - leaking them would exhaust the connection pool
// after enough retries, which turns an intermittent problem into a permanent
// one.
func Do(ctx context.Context, p Policy, log Logger, what string,
	send func() (*http.Response, error)) (*http.Response, error) {
	if p.Attempts < 1 {
		p.Attempts = 1
	}
	var lastErr error
	for n := 1; n <= p.Attempts; n++ {
		resp, err := send()
		if !Retryable(resp, err) {
			return resp, err
		}
		if err != nil {
			lastErr = err
		} else {
			lastErr = fmt.Errorf("HTTP %d", resp.StatusCode)
		}

		// Last attempt: hand back exactly what happened rather than a summary,
		// so the caller can report the real status or error.
		total := p.AttemptsFor(err)
		if n >= total {
			return resp, err
		}

		wait := p.Wait(n, resp)
		p.Announce(err, wait, n+1, total)
		if resp != nil {
			drain(resp)
		}
		if log != nil {
			log.D1(1, "%s failed (%v), retrying in %v  [attempt %d of %d]",
				what, lastErr, wait.Round(time.Millisecond), n+1, total)
		}
		if err := p.pause(ctx, wait); err != nil {
			// Cancelled mid-backoff. Report the cancellation rather than the
			// HTTP failure that led here: the caller asked to stop, and that
			// is the more useful thing to say.
			return nil, err
		}
	}
	return nil, lastErr
}

// drain empties and closes a response so its connection returns to the pool.
func drain(resp *http.Response) {
	if resp.Body == nil {
		return
	}
	// Bounded: a huge error body is not worth reading in full just to recycle
	// one connection.
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	_ = resp.Body.Close()
}

// SetJitterForTest replaces the jitter source.
//
// Exported because the test that matters lives in package main: it has to
// exercise the policy newClient actually builds, not one assembled by hand. An
// earlier test did the latter and passed while the shipped flag was inert.
func (p *Policy) SetJitterForTest(f func() float64) { p.jitter = f }

// fatalError marks an error that must never be retried.
type fatalError struct{ err error }

func (f fatalError) Error() string { return f.err.Error() }
func (f fatalError) Unwrap() error { return f.err }

// Fatal marks an error as permanent, so Do gives up immediately.
//
// For failures that happen BEFORE anything leaves the machine: a request that
// will not build, a file that will not open. Retrying those spends the whole
// schedule to arrive at the same answer, which turns a fast clear error into
// something that looks like a hang.
//
// The error is wrapped rather than replaced, so errors.Is and errors.As still
// see the original.
func Fatal(err error) error {
	if err == nil {
		return nil
	}
	return fatalError{err}
}

// IsFatal reports whether an error was marked permanent.
func IsFatal(err error) bool {
	var f fatalError
	return errors.As(err, &f)
}

// parseRetryAfter reads BOTH forms RFC 7231 defines for the header.
//
// Only the numeric-seconds form was handled. The HTTP-date form -
//
//	Retry-After: Wed, 21 Oct 2026 07:28:00 GMT
//
// - failed strconv.Atoi and fell through to the fixed backoff schedule, so a
// server asking for a specific wait was silently ignored while -AiHelp said
// "Retry-After is honoured" without qualification. Nexus itself sends the
// numeric form, which is why this never bit; a proxy or a load balancer in
// front of it is under no such obligation.
//
// A date already in the past yields zero, not a negative wait: the server is
// saying "now", and a negative duration would skip the backoff entirely.
func parseRetryAfter(retryAfter string, now time.Time) (time.Duration, bool) {
	retryAfter = strings.TrimSpace(retryAfter)
	if retryAfter == "" {
		return 0, false
	}
	if secs, err := strconv.Atoi(retryAfter); err == nil {
		if secs < 0 {
			return 0, false
		}
		return time.Duration(secs) * time.Second, true
	}
	when, err := http.ParseTime(retryAfter)
	if err != nil {
		return 0, false
	}
	if d := when.Sub(now); d > 0 {
		return d, true
	}
	return 0, true
}
