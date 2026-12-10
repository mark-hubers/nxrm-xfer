package xfer

import "fmt"

// State is the verdict for one transfer, and its zero value means FAILURE.
//
// One outcome type serves every transfer, so the verdict is derived once.
//
// # WHY THIS EXISTS
//
// Each command used to re-derive its own verdict from a different and partly
// overlapping set of signals: PushResult{Uploaded, Skipped, Refused} with no
// Failed, PullResult{Skipped, Failed} with no Refused, a Summary carrying all
// four, a separate firstErr, a separate local counter, and a worker slice whose
// zero value was indistinguishable from a completed transfer.
//
// That last one was a live bug. A panicking worker never assigned its slot, so
// the slot kept the zero value - err nil, every boolean false - and the command
// read it as a finished file. Nothing was uploaded, nothing was counted, and
// the process exited 0.
//
// # THE FIX IS THE ZERO VALUE, NOT A CHECK
//
// StateFailed is iota, so an Outcome that was never filled in is already a
// failure. There is no code path to forget. A check can be omitted; a zero
// value cannot.
type State uint8

const (
	// StateFailed is FIRST on purpose. See the type comment: an unwritten
	// Outcome must read as a failure, not as a success.
	//
	// It means a VERDICT of failure: the bytes moved and something afterwards
	// said they are not right. That is different from never getting there.
	StateFailed State = iota

	// StateErrored means the transfer could not be COMPLETED - a connection
	// reset, a cancellation, a panic, a 401 on this file.
	//
	// Kept apart from StateFailed because the two need different exit codes and
	// different reactions. Counting them together meant a server dying mid-run
	// reported "bytes moved but the checksum did not match afterwards" for
	// files that were never sent, and a pipeline started a data-corruption
	// recovery it did not need.
	StateErrored

	// StateTransferred means bytes actually moved.
	StateTransferred

	// StateSkipped means the comparison said there was nothing to do. This is
	// the successful outcome the tool exists to produce.
	StateSkipped

	// StateRefused means the tool declined before contacting the server - a
	// file it could not build coordinates for, for example. Not an error, and
	// not a transfer.
	StateRefused

	// StateWouldTransfer means -Dryrun decided this file WOULD move, and then
	// nothing moved.
	//
	// -Dryrun's entire job is to answer "what would happen", so "would happen"
	// has to be something this type can say. Before it existed the dry-run
	// branch set a Reason and no flag, and the two converters fell through to
	// two different defaults: push reported an internal error and exited
	// non-zero, and pull reported the files as DOWNLOADED and counted bytes
	// that never moved.
	//
	// Reusing StateTransferred cannot work. The summary adds Size to the bytes
	// moved, and a preview that claims to have moved 44 MB is worse than no
	// preview at all.
	StateWouldTransfer
)

// String names the state for debug output.
func (s State) String() string {
	switch s {
	case StateTransferred:
		return "TRANSFER"
	case StateErrored:
		return "ERROR"
	case StateSkipped:
		return "SKIP"
	case StateRefused:
		return "REFUSE"
	case StateWouldTransfer:
		return "WOULD"
	default:
		return "FAILED"
	}
}

// Outcome is what happened to one file.
//
// It carries everything both consumers need - the decision table and the
// summary - so neither has to reconstruct it from booleans.
type Outcome struct {
	State State

	// Err is set when a fault produced the outcome, rather than a verdict.
	//
	// So it belongs to StateErrored - could not complete - and to the subset of
	// StateFailed that came from an error. A checksum mismatch is a failure
	// with a Reason and no Err: the transfer worked and the answer was wrong.
	//
	// This said "only when State is StateFailed" until StateErrored was added,
	// which is now the state that most often carries one.
	Err error

	LocalPath string
	AssetPath string
	Size      int64

	LocalHash  string
	RemoteHash string
	HashAlgo   string

	LocalModified  string
	RemoteModified string

	// Reason says WHY, in the words a person reads under the table row.
	Reason string
}

// Failedf builds a failure outcome, which is what a panic or a transport error
// becomes.
func Failedf(localPath string, err error) Outcome {
	return Outcome{State: StateErrored, LocalPath: localPath, Err: err}
}

// Broke reports whether this outcome is any kind of failure - a bad verdict or
// a transfer that never completed. Both mean the run did not fully succeed.
func (o Outcome) Broke() bool {
	return o.State == StateFailed || o.State == StateErrored
}

// Moved reports whether bytes actually crossed the wire.
func (o Outcome) Moved() bool { return o.State == StateTransferred }

// WillMove reports whether this file moves or would move, which is the question
// the Upload?/Download? column asks.
//
// Moved() alone answered NO for a dry-run file that would be uploaded - the
// same lie the summary was telling, on a second surface.
func (o Outcome) WillMove() bool {
	return o.State == StateTransferred || o.State == StateWouldTransfer
}

// Outcome converts a pull result, folding in any error from the attempt.
//
// The error takes precedence: a result carrying an error is a failure whatever
// its booleans say, and deciding that here rather than at each call site is the
// point of having one type.
func (r PullResult) Outcome(err error) Outcome {
	o := Outcome{
		LocalPath: r.LocalPath, AssetPath: r.AssetPath, Size: r.Size,
		LocalHash: r.LocalHash, HashAlgo: r.HashAlgo,
		LocalModified: r.LocalModified, Reason: r.Reason,
	}
	switch {
	case err != nil:
		// Could not complete. Not a verdict about the bytes.
		o.State, o.Err = StateErrored, err
	case r.Failed:
		o.State = StateFailed
	case r.Skipped:
		o.State = StateSkipped
	case r.Would:
		o.State = StateWouldTransfer
	case r.Downloaded:
		o.State = StateTransferred
	default:
		// Every result must land in a state, and the default must not be a
		// success. This used to be StateTransferred, so a pull that reported
		// none of the above was counted as a completed download - which is how
		// -Dryrun came to report files it had never fetched.
		o.State = StateErrored
		o.Err = fmt.Errorf("internal: pull reported no outcome for %s", r.LocalPath)
	}
	return o
}

// Outcome converts a push result, folding in any error from the attempt.
func (r PushResult) Outcome(err error) Outcome {
	o := Outcome{
		LocalPath: r.LocalPath, AssetPath: r.AssetPath, Size: r.Size,
		LocalHash: r.LocalHash, RemoteHash: r.RemoteHash, HashAlgo: r.HashAlgo,
		LocalModified: r.LocalModified, RemoteModified: r.RemoteModified,
		Reason: r.Reason,
	}
	switch {
	case err != nil:
		o.State, o.Err = StateErrored, err
	case r.Failed:
		o.State = StateFailed
	case r.Refused:
		o.State = StateRefused
	case r.Skipped:
		o.State = StateSkipped
	case r.Would:
		o.State = StateWouldTransfer
	case r.Uploaded:
		o.State = StateTransferred
	default:
		// Every result must land in a state. A push that reports none of the
		// above has not been described, and describing it as success is the
		// mistake this type exists to prevent.
		o.State = StateErrored
		o.Err = fmt.Errorf("internal: push reported no outcome for %s", r.LocalPath)
	}
	return o
}
