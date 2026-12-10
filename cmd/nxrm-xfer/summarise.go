package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/mark-hubers/nxrm-xfer/internal/dbg"
	"github.com/mark-hubers/nxrm-xfer/internal/ui"
	"github.com/mark-hubers/nxrm-xfer/internal/xfer"
)

// One place that turns outcomes into a table, a summary, and an exit code.
//
// Push and pull each used to do this themselves, from different signals, and
// they disagreed. push counted failures into a local variable that never
// reached the summary, so exit 4 was documented and unreachable. pull checked
// firstErr before the verify count, so a run with one dropped connection and
// three corrupted downloads reported "something unexpected" rather than naming
// the corruption it already knew about.
//
// Both are the same bug: the verdict was derived twice, in two places, from
// overlapping state. Deriving it once is the fix.

// direction describes which way a command moves bytes, for the path lines.
type direction struct {
	verb string // "Uploaded" or "Downloaded"
	// localDateCol names the local-side date column. A FIELD, not derived
	// from verb: deriving it meant rewording a display string silently
	// flipped a column header.
	localDateCol string
	wouldVerb    string // "upload" or "download", for the -Dryrun summary
	actLabel     string // the question the first column answers
	localCol     string
	fromLabel    string
	toLabel      string
	// fromTo renders the two full paths for one outcome, in transfer order.
	fromTo func(o xfer.Outcome, repo string) (from, to string)
}

var pullDirection = direction{
	verb: "Downloaded", wouldVerb: "download", localDateCol: "Target_Modified",
	actLabel: "Download?", localCol: "Target_Hash",
	fromLabel: "from nexus", toLabel: "to   local",
	fromTo: func(o xfer.Outcome, repo string) (string, string) {
		return repo + "/" + strings.TrimPrefix(o.AssetPath, "/"), absOrAsGiven(o.LocalPath)
	},
}

var pushDirection = direction{
	verb: "Uploaded", wouldVerb: "upload", localDateCol: "Local_Modified",
	actLabel: "Upload?", localCol: "Local_Hash",
	fromLabel: "from local", toLabel: "to   nexus",
	fromTo: func(o xfer.Outcome, repo string) (string, string) {
		return absOrAsGiven(o.LocalPath), repo + "/" + strings.TrimPrefix(o.AssetPath, "/")
	},
}

// summarise builds the table and the summary from the outcomes, in order.
//
// Runs on one goroutine after every worker has finished, so the counters need
// no locking and the table is reproducible between runs.
func summarise(outcomes []xfer.Outcome, dir direction, repo string,
	d *dbg.Writer) (ui.Table, ui.Summary, error) {

	tbl := ui.Table{
		ActLabel: dir.actLabel, LocalCol: dir.localCol, RemoteCol: "Nexus_Hash",
		LocalDateCol: dir.localDateCol, RemoteDateCol: "Nexus_Modified",
		FromLabel: dir.fromLabel, ToLabel: dir.toLabel,
	}
	sum := ui.Summary{Verb: dir.verb, WouldVerb: dir.wouldVerb}

	var firstErr error
	for _, o := range outcomes {
		// An outcome carrying an error never reaches the table: there is no
		// row to draw for a file that has no verdict.
		if o.Err != nil {
			if firstErr == nil {
				firstErr = o.Err
			}
			sum.Errored++
			d.Decision("ERROR", filepath.Base(o.LocalPath), o.Err.Error())
			// Named on stderr, not only at debug level. A fifty file push with
			// three differently broken files used to report the first error and
			// a count - which files, and why, needed a rerun with -Debug1. This
			// output gets pasted into tickets.
			fmt.Fprintf(os.Stderr, "   -ERROR-  %s: %v\n",
				filepath.Base(o.LocalPath), o.Err)
			continue
		}

		from, to := dir.fromTo(o, repo)
		tbl.Rows = append(tbl.Rows, ui.Row{
			Act: o.WillMove(), Bytes: o.Size,
			LocalHash: o.LocalHash, RemoteHash: o.RemoteHash,
			NexusModified: o.RemoteModified, LocalModified: o.LocalModified,
			From: from, To: to, Note: o.Reason,
		})
		d.Decision(o.State.String(), filepath.Base(o.LocalPath), o.Reason)

		switch o.State {
		case xfer.StateFailed:
			sum.Failed++
		case xfer.StateErrored:
			sum.Errored++
		case xfer.StateRefused:
			sum.Refused++
		case xfer.StateSkipped:
			sum.Skipped++
			sum.SkipBytes += o.Size
		case xfer.StateTransferred:
			sum.Count++
			sum.Bytes += o.Size
		case xfer.StateWouldTransfer:
			sum.Would++
			sum.WouldBytes += o.Size
		}
	}
	return tbl, sum, firstErr
}

// verdict maps a finished run to the error the exit code comes from.
//
// The ORDER matters and is the fix for a real defect. It used to check firstErr
// first, so a run with one connection reset and three corrupted downloads
// reported exit 1, "something unexpected", even though it knew four files had
// failed verification. A verify failure is more specific and more actionable,
// so it is named first.
func verdict(sum ui.Summary, firstErr error) error {
	broken := sum.Failed + sum.Errored
	total := broken + sum.Count + sum.Skipped + sum.Refused + sum.Would

	switch {
	case broken > 0 && sum.Count > 0:
		// Some of it landed and some did not. Recovering from that is a
		// different job to recovering from a run that moved nothing.
		return fmt.Errorf("%w: %d of %d file(s) failed", errPartial, broken, total)

	case sum.Failed > 0:
		// A VERDICT. Bytes moved and the checksum disagreed, which is the only
		// thing exit 4 is supposed to mean.
		//
		// firstErr is NOT quoted as the first verification failure, because it
		// can never be one. A verify failure carries a Reason and never an Err,
		// so firstErr only ever comes from an ERRORED outcome. A run with two
		// checksum failures and one connection reset used to report
		// "verification failed: 2 file(s), first: connection reset" - naming a
		// transport error as a verification result. It is still worth
		// mentioning, as something else that went wrong in the same run.
		if firstErr != nil {
			return fmt.Errorf("%w: %d file(s); a transfer also failed: %w",
				errVerifyFailed, sum.Failed, firstErr)
		}
		return fmt.Errorf("%w: %d file(s)", errVerifyFailed, sum.Failed)

	case sum.Errored > 0:
		// Nothing was verified because nothing arrived. Report the underlying
		// cause and let it keep its own code - an auth failure stays exit 3
		// rather than being flattened into "corrupt data".
		if firstErr != nil {
			return firstErr
		}
		return fmt.Errorf("%d file(s) did not transfer", sum.Errored)

	case firstErr != nil:
		return firstErr

	case sum.Refused > 0 && sum.Count == 0 && sum.Skipped == 0 && sum.Would == 0:
		// EVERY file was refused and nothing was transferred or skipped.
		//
		// Refusal is per-file and routine - maven sidecars are refused on every
		// push - so it does not fail a run on its own. But a run where nothing
		// else happened is not a success: pushing a tree at a repository whose
		// format has no upload rules refused every file and then reported
		// success, which is the whole-run version of the failure this tool
		// exists to avoid.
		return fmt.Errorf("%w: all %d file(s) were refused, nothing was transferred",
			errUsage, sum.Refused)

	default:
		return nil
	}
}
