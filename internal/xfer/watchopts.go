package xfer

import "time"

// Watch settings shared by Puller and Pusher.
//
// One type rather than two sets of fields, because the previous time these
// paths each carried their own copy of a transfer rule they drifted: the
// upload had its own transient-status list and a status added to one was
// silently missing from the other. A shared struct makes drift impossible
// rather than merely unlikely.
type Watch struct {
	// ProgressEvery is how often a progress line is printed. Zero means the
	// default; a negative value means never.
	ProgressEvery time.Duration

	// StallAfter is how long without a single byte counts as stalled. Zero
	// means the default; a negative value disables detection entirely, which
	// is a foot-gun and is why it takes a deliberate negative rather than a
	// zero.
	StallAfter time.Duration

	// Report receives each progress line. Nil prints nothing and STILL
	// detects stalls -- silence is a display choice, hanging forever is not.
	Report func(string)
}

// DEFAULTS, and why these numbers.
//
// A minute between lines is slow enough that a ten-minute transfer produces
// ten lines rather than a wall, and fast enough that a person watching a
// build log is never left wondering for long. It also sits inside the
// silence timeout of every CI system in use here, so a long transfer cannot
// be killed for looking idle.
//
// Two minutes of complete silence is a stall. That is deliberately generous:
// a Nexus under load, or a link that briefly drops to nothing, must not be
// declared dead. The number that matters is not how quickly a hang is caught
// but that it is caught at all -- the previous behaviour was a five-minute
// deadline on the WHOLE request, which killed healthy large transfers and
// let a socket that died in the first second run the full five minutes.
const (
	defaultProgressEvery = time.Minute
	defaultStallAfter    = 2 * time.Minute
)

func (w Watch) progressEvery() time.Duration {
	switch {
	case w.ProgressEvery < 0:
		return time.Duration(1 << 62) // effectively never
	case w.ProgressEvery == 0:
		return defaultProgressEvery
	default:
		return w.ProgressEvery
	}
}

func (w Watch) stallAfter() time.Duration {
	switch {
	case w.StallAfter < 0:
		return 0 // 0 disables the check in the watcher
	case w.StallAfter == 0:
		return defaultStallAfter
	default:
		return w.StallAfter
	}
}

func (w Watch) progressTo() func(string) { return w.Report }
