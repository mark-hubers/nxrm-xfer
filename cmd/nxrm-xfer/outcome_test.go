package main

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mark-hubers/nxrm-xfer/internal/ui"
	"github.com/mark-hubers/nxrm-xfer/internal/xfer"
)

// A panicking worker must be a FAILURE, never a silent success.
//
// This was a live bug. The recover did not write to the slot, so it kept the
// zero value - err nil, every boolean false - and the command read it as a
// completed transfer. Nothing was uploaded, nothing was counted, the process
// exited 0, and the only trace was a line on stdout.
func TestPanickingWorkerIsAFailureNotASuccess(t *testing.T) {
	outcomes := runTransfers(3, 1,
		func(i int) string { return fmt.Sprintf("file-%d.jar", i) },
		func(i int) xfer.Outcome {
			if i == 1 {
				panic("something went badly wrong")
			}
			return xfer.Outcome{State: xfer.StateTransferred, Size: 10}
		})

	if len(outcomes) != 3 {
		t.Fatalf("got %d outcomes, want 3", len(outcomes))
	}
	// StateErrored, not StateFailed: the transfer never completed, so there is
	// no verdict about the bytes. Both are failures - Broke() covers that - but
	// they earn different exit codes.
	if outcomes[1].State != xfer.StateErrored {
		t.Errorf("the panicking item is state %v, want StateErrored", outcomes[1].State)
	}
	if !outcomes[1].Broke() {
		t.Error("a panicking item does not count as broken")
	}
	if outcomes[1].Err == nil {
		t.Error("the panicking item carries no error - a caller cannot report it")
	}
	if !strings.Contains(outcomes[1].Err.Error(), "panic") {
		t.Errorf("the error does not mention the panic: %v", outcomes[1].Err)
	}
	// The others must still complete. One bad file must not lose the rest.
	for _, i := range []int{0, 2} {
		if outcomes[i].State != xfer.StateTransferred {
			t.Errorf("item %d was lost: %v", i, outcomes[i].State)
		}
	}
}

// The structural guarantee, stated directly.
func TestZeroOutcomeIsAFailure(t *testing.T) {
	var zero xfer.Outcome
	if zero.State != xfer.StateFailed {
		t.Fatal("the zero Outcome is not a failure - an unwritten slot would read as success")
	}
	if zero.Moved() {
		t.Error("the zero Outcome claims bytes moved")
	}
}

// A panic must reach the exit code, not just the log.
func TestPanicReachesTheExitCode(t *testing.T) {
	outcomes := runTransfers(2, 1,
		func(i int) string { return fmt.Sprintf("file-%d.jar", i) },
		func(i int) xfer.Outcome {
			if i == 0 {
				panic("boom")
			}
			return xfer.Outcome{State: xfer.StateTransferred, Size: 5}
		})
	_, sum, firstErr := summarise(outcomes, pushDirection, "repo", nil)
	if sum.Errored != 1 {
		t.Errorf("summary counted %d errored, want 1", sum.Errored)
	}
	if sum.Failed != 0 {
		t.Errorf("a panic was counted as a verify failure: %d", sum.Failed)
	}
	err := verdict(sum, firstErr)
	if err == nil {
		t.Fatal("a run containing a panic returned no error - it would exit 0")
	}
	if code := exitCodeFor(err); code == exitOK {
		t.Errorf("exit %d - a panicking transfer exited successfully", code)
	}
}

// A VERDICT of failure earns exit 4.
//
// Exit 4 means "bytes moved and the checksum did not match afterwards". It is
// only correct when something actually arrived.
func TestVerifyVerdictEarnsExitFour(t *testing.T) {
	err := verdict(ui.Summary{Failed: 4}, nil)
	if got := exitCodeFor(err); got != exitVerify {
		t.Errorf("exit %d, want %d", got, exitVerify)
	}
}

// A run where NOTHING arrived must not report corrupted data.
//
// This is the case an earlier test had backwards. It built a summary containing
// only a transport error, asserted exit 4, and carried a comment claiming those
// files "failed verification" - they never reached verification. A pipeline
// branching on the documented codes would start a data-corruption recovery for
// a server that was simply down.
func TestTransportFailuresDoNotReportCorruption(t *testing.T) {
	err := verdict(ui.Summary{Errored: 4}, errors.New("connection reset"))
	if got := exitCodeFor(err); got == exitVerify {
		t.Error("a run that moved nothing reported a checksum failure")
	}
	// The real cause has to survive, or the reader is told nothing useful.
	if !strings.Contains(err.Error(), "connection reset") {
		t.Errorf("the original error was dropped: %v", err)
	}
}

// An auth failure keeps its own code rather than being flattened.
func TestAuthFailureKeepsExitThreeThroughTheSummary(t *testing.T) {
	authErr := fmt.Errorf("%w: rejected", errAuthFailed)
	err := verdict(ui.Summary{Errored: 3}, authErr)
	if got := exitCodeFor(err); got != exitAuth {
		t.Errorf("exit %d, want %d - a credential problem is not corruption", got, exitAuth)
	}
}

// Both kinds together still read as partial when some of it landed.
func TestMixedFailuresWithSuccessesArePartial(t *testing.T) {
	err := verdict(ui.Summary{Count: 2, Failed: 1, Errored: 1}, nil)
	if got := exitCodeFor(err); got != exitPartial {
		t.Errorf("exit %d, want %d", got, exitPartial)
	}
}

func TestPartialWhenSomeSucceededAndSomeFailed(t *testing.T) {
	// "Half the artifacts are on the server" is a different recovery from
	// "nothing was uploaded".
	err := verdict(ui.Summary{Count: 3, Errored: 2}, nil)
	if got := exitCodeFor(err); got != exitPartial {
		t.Errorf("exit %d, want %d", got, exitPartial)
	}
}

func TestCleanRunReturnsNoError(t *testing.T) {
	// The positive control. A verdict that always fails is not a verdict.
	if err := verdict(ui.Summary{Count: 2, Skipped: 5}, nil); err != nil {
		t.Errorf("a clean run returned %v", err)
	}
}

// A push result that describes no outcome must not be read as success.
func TestUndescribedPushResultIsAFailure(t *testing.T) {
	o := xfer.PushResult{LocalPath: "/x/y.jar"}.Outcome(nil)
	if !o.Broke() {
		t.Errorf("a result with no state set became %v", o.State)
	}
	if o.Err == nil {
		t.Error("no error explaining the undescribed outcome")
	}
}

// An error beats the booleans. A result carrying an error is a failure whatever
// else it says.
func TestErrorWinsOverResultBooleans(t *testing.T) {
	o := xfer.PushResult{Uploaded: true}.Outcome(errors.New("HTTP 500"))
	if o.State != xfer.StateErrored {
		t.Errorf("Uploaded=true with an error became %v", o.State)
	}
	p := xfer.PullResult{Skipped: true}.Outcome(errors.New("HTTP 500"))
	if p.State != xfer.StateErrored {
		t.Errorf("Skipped=true with an error became %v", p.State)
	}
}

// The ordering promise, run with real concurrency.
//
// runTransfers documents that outcomes come back IN INDEX ORDER, which is what
// makes the table reproducible between runs - two runs of the same job produce
// the same rows in the same places, so they can be compared line by line.
//
// Every test ran it with ONE worker, where index order is the only order there
// is. So the guarantee that needed proving, that it survives concurrency, was
// never exercised at all.
//
// The work finishes in deliberately reversed order: the first item sleeps
// longest, the last returns immediately. If results were appended as they
// completed rather than written by index, this comes back backwards.
func TestOutcomesComeBackInIndexOrderWithManyWorkers(t *testing.T) {
	const n = 24

	outcomes := runTransfers(n, 8,
		func(i int) string { return fmt.Sprintf("file-%02d.jar", i) },
		func(i int) xfer.Outcome {
			// Earlier items take longer, so completion order is not index order.
			time.Sleep(time.Duration(n-i) * time.Millisecond)
			return xfer.Outcome{
				State:     xfer.StateTransferred,
				LocalPath: fmt.Sprintf("file-%02d.jar", i),
				Size:      10,
			}
		})

	if len(outcomes) != n {
		t.Fatalf("got %d outcomes, want %d", len(outcomes), n)
	}
	for i, o := range outcomes {
		want := fmt.Sprintf("file-%02d.jar", i)
		if o.LocalPath != want {
			t.Errorf("slot %d holds %q, want %q - results are in completion order",
				i, o.LocalPath, want)
		}
	}
}

// A panic in one worker must not corrupt the slots of the others.
//
// The recover writes into out[i], and every other worker is writing into its
// own slot at the same time. This is the case where an ordering bug and a data
// race would look identical, so it runs under -race with the panic in the
// middle of the batch rather than at either edge.
func TestAPanicUnderConcurrencyLeavesEveryOtherSlotIntact(t *testing.T) {
	const n = 16
	const boom = 7

	outcomes := runTransfers(n, 8,
		func(i int) string { return fmt.Sprintf("file-%02d.jar", i) },
		func(i int) xfer.Outcome {
			if i == boom {
				panic("a worker fell over")
			}
			return xfer.Outcome{
				State:     xfer.StateTransferred,
				LocalPath: fmt.Sprintf("file-%02d.jar", i),
				Size:      10,
			}
		})

	for i, o := range outcomes {
		if i == boom {
			if o.State != xfer.StateErrored {
				t.Errorf("the panicking slot is %v, want StateErrored", o.State)
			}
			if !o.Broke() {
				t.Error("the panicking slot does not count as broken")
			}
			// It has to name the file, or the run says only that SOMETHING
			// panicked - across 16 concurrent workers that is not actionable.
			if o.Err == nil || !strings.Contains(o.Err.Error(), "file-07.jar") {
				t.Errorf("the panic does not name the file: %v", o.Err)
			}
			continue
		}
		want := fmt.Sprintf("file-%02d.jar", i)
		if o.LocalPath != want {
			t.Errorf("slot %d holds %q, want %q", i, o.LocalPath, want)
		}
		if o.Broke() {
			t.Errorf("slot %d was broken by another worker's panic", i)
		}
	}
}
