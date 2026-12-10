// Package ui renders the decision table.
//
// The table is not decoration. It is the thing a person reads to answer "is it
// about to do the right thing", and it has to be readable at a glance: fixed
// columns, the decision first, and the two checksums side by side so a
// difference is visible without comparing long strings.
//
// Both checksum columns truncate to the SAME width. Truncating them differently
// would let two different hashes look identical, which is the one thing this
// table must never do. The full values are available with -Debug2.
package ui

import (
	"fmt"
	"strings"
	"time"

	"github.com/mark-hubers/nxrm-xfer/internal/human"
)

// Row is one file's decision.
type Row struct {
	Act        bool // will it be transferred
	LocalHash  string
	RemoteHash string

	// Both sides' timestamps. Seeing them together is how you tell a file that
	// genuinely changed from one that was merely re-pushed, which is the whole
	// question this tool exists to keep answerable.
	NexusModified string
	LocalModified string

	Bytes int64

	// From and To are FULL paths, never shortened.
	//
	// An asset path on its own does not say where a file actually came from or
	// where it actually landed, and those are the two things someone reading
	// this needs. They go on their own lines under the row rather than into a
	// column, so they can be complete without making the table wide.
	From string
	To   string

	Note string // why it was refused or skipped, shown under the row
}

// Table renders rows under a heading.
type Table struct {
	// ActLabel is the question the first column answers: "Upload?" or
	// "Download?". Naming the action rather than saying "Yes" makes a printed
	// log readable months later without knowing which command produced it.
	ActLabel  string
	LocalCol  string // "Local_Hash" or "Target_Hash"
	RemoteCol string

	// DateCols name the two timestamp columns, in the order they appear.
	LocalDateCol  string
	RemoteDateCol string

	// FromLabel and ToLabel say which side is which on the path lines: a pull
	// runs nexus to local, a push runs local to nexus. Naming them removes any
	// doubt about which of the two paths is the source.
	FromLabel string
	ToLabel   string

	Rows []Row
}

const (
	// Wide enough for the widest header, "Target_Hash", or the heading overflows
	// the rule beneath it and the columns stop lining up.
	hashWidth = 10
	dateWidth = 17
	actWidth  = 9
)

// trunc shortens with a marker, so a cut value can never be mistaken for a
// complete one.
func trunc(s string, n int) string {
	if s == "" {
		return "NA"
	}
	if len(s) <= n {
		return s
	}
	return s[:n-1] + "~"
}

// Render writes the table. An empty table prints nothing, because a heading
// over no rows reads like a failure when it usually means there was no work.
//
// # THE FULL PATHS ARE THE POINT
//
// An earlier version put a shortened asset path in a column. That is close to
// useless: it does not say which server or repository it came from, and it says
// nothing at all about where the bytes actually landed. Both paths now appear
// in full on their own lines under each row.
//
// Doing it this way also made the table NARROWER - the 46-column name field is
// gone - so there is more information in less width.
func (t Table) Render(w interface{ WriteString(string) (int, error) }) {
	if len(t.Rows) == 0 {
		return
	}

	// Header and rule use the SAME widths as the rows. Building them separately
	// with different numbers is how a table drifts out of alignment.
	// The decision is RIGHT aligned so True and False stack under the question
	// mark and the eye can run straight down the column.
	line := func(act, local, remote, lmod, rmod, bytes string) string {
		return fmt.Sprintf(" %*s %-*s %-*s %-*s %-*s %10s",
			actWidth, act, hashWidth, local, hashWidth, remote,
			dateWidth, lmod, dateWidth, rmod, bytes)
	}
	localDate, remoteDate := t.LocalDateCol, t.RemoteDateCol
	if localDate == "" {
		localDate = "Local_Modified"
	}
	if remoteDate == "" {
		remoteDate = "Nexus_Modified"
	}

	header := line(t.ActLabel, t.LocalCol, t.RemoteCol, localDate, remoteDate, "Size")
	rule := line(strings.Repeat("-", actWidth), strings.Repeat("-", hashWidth),
		strings.Repeat("-", hashWidth), strings.Repeat("-", dateWidth),
		strings.Repeat("-", dateWidth), strings.Repeat("-", 10))

	write(w, "\n"+header+"\n"+rule+"\n")

	// Indent under the decision column, so the path lines hang beneath their row
	// and the eye can still run down the True/False column uninterrupted.
	indent := strings.Repeat(" ", actWidth+2)

	from, to := t.FromLabel, t.ToLabel
	if from == "" {
		from = "from"
	}
	if to == "" {
		to = "to"
	}
	labelWidth := len(from)
	if len(to) > labelWidth {
		labelWidth = len(to)
	}

	for _, r := range t.Rows {
		act := "False"
		if r.Act {
			act = "True"
		}
		write(w, line(act,
			trunc(r.LocalHash, hashWidth),
			trunc(r.RemoteHash, hashWidth),
			shortDate(r.LocalModified),
			shortDate(r.NexusModified),
			human.Size(r.Bytes))+"\n")

		if r.From != "" {
			write(w, fmt.Sprintf("%s%-*s  %s\n", indent, labelWidth, from, r.From))
		}
		if r.To != "" {
			write(w, fmt.Sprintf("%s%-*s  %s\n", indent, labelWidth, to, r.To))
		}
		if r.Note != "" {
			write(w, fmt.Sprintf("%s%s\n", indent, r.Note))
		}
	}
	write(w, "\n")
}

func write(w interface{ WriteString(string) (int, error) }, s string) {
	// The return is deliberately ignored for stdout: a failed write to a closed
	// pipe is not worth aborting a transfer that already succeeded, and there is
	// nowhere left to report it to.
	_, _ = w.WriteString(s)
}

// Summary is the closing line.
type Summary struct {
	Verb      string // "Uploaded" or "Downloaded"
	Count     int
	Bytes     int64
	Skipped   int
	SkipBytes int64 // what comparing first saved
	Refused   int

	// Failed is a VERDICT: bytes moved and the checksum disagreed.
	Failed int

	// Errored is a transfer that never completed - a reset, a
	// cancellation, a panic. Separate because the two deserve different
	// exit codes: counting them together reported corruption for files
	// that were never sent.
	Errored int

	// Would and WouldBytes are what -Dryrun says would move. Counted apart
	// from Bytes on purpose: a preview that reports bytes as moved is worse
	// than no preview, because it is believed.
	Would      int
	WouldBytes int64

	// WouldVerb is the plain form - "upload" or "download".
	WouldVerb string
}

// String renders the summary.
//
// Bytes NOT moved is reported alongside bytes moved, because that number is the
// whole point of the tool and is otherwise invisible: a run that does nothing
// looks the same as a run with nothing to do.
//
// The count is labelled "Failed" and not "FailedVerify" because failing is no
// longer only a checksum mismatch - it covers a cancelled transfer, a panic and
// a transport error. A run stopped with Ctrl-C reported "FailedVerify: 19" for
// files that were never verified because they were never sent.
func (s Summary) String() string {
	b := &strings.Builder{}
	if s.Would > 0 {
		// A dry run leads with what WOULD happen, because that is the only
		// thing it found out. "Uploaded: 0" first would bury the answer.
		fmt.Fprintf(b, "   Would %s: %d (%s)", s.WouldVerb, s.Would,
			human.Size(s.WouldBytes))
	}
	if s.Would == 0 || s.Count > 0 {
		fmt.Fprintf(b, "   %s: %d (%s)", s.Verb, s.Count, human.Size(s.Bytes))
	}
	fmt.Fprintf(b, "   Skipped: %d (%s not moved)",
		s.Skipped, human.Size(s.SkipBytes))
	if s.Refused > 0 {
		fmt.Fprintf(b, "   Refused: %d", s.Refused)
	}
	if s.Failed > 0 {
		fmt.Fprintf(b, "   Failed: %d", s.Failed)
	}
	if s.Errored > 0 {
		fmt.Fprintf(b, "   Errored: %d", s.Errored)
	}
	if s.Would > 0 {
		// Said outright rather than implied by the word "would", because this
		// line is what gets pasted into a ticket on its own.
		b.WriteString("   Nothing was changed.")
	}
	return b.String()
}

// ShortDate is shortDate, exported so other output uses the same rule.
// A second date format elsewhere is how a run comes to look like it
// disagrees with itself about when something happened.
func ShortDate(s string) string { return shortDate(s) }

// displayZone is the zone the Nexus timestamps are shown in.
//
// A variable rather than a direct call to time.Local so a test can pin a real
// non-UTC zone. Without the seam the timezone test computed its expectation
// with the same time.Local the code uses, so on a UTC machine - which is what
// CI runs on - deleting the conversion left both sides agreeing and the test
// passing. It guarded its bug only on a developer laptop.
var displayZone = time.Local

// shortDate renders a timestamp in LOCAL time, short enough for the column.
//
// # THE ZONE MATTERS MORE THAN THE FORMAT
//
// Nexus returns UTC. A file's mtime on disk is local. Showing one of each put
// two columns side by side that could not be compared - a file pushed seconds
// ago read as "local 18:30, nexus 23:30", a five hour gap that looks like it
// changed this afternoon. That defeats the entire reason for having both.
//
// So anything parseable is converted to local time. The PowerShell tools always
// did this; this is catching up with them.
//
// Seconds and the zone are dropped deliberately: at a glance nobody compares
// seconds, and a truncated ISO string with a marker on the end reads as an
// error.
func shortDate(s string) string {
	if s == "" {
		return "NA"
	}

	// Nexus sends ISO 8601, in more than one shape depending on the endpoint.
	for _, layout := range []string{
		time.RFC3339,
		"2006-01-02T15:04:05.999Z0700",
		"2006-01-02T15:04:05.999-07:00",
		"2006-01-02T15:04:05Z",
	} {
		if parsed, err := time.Parse(layout, s); err == nil {
			return parsed.In(displayZone).Format("2006-01-02 15:04")
		}
	}

	// Already formatted locally by the caller - a file mtime. Left alone: it is
	// local time already, and re-parsing it without a zone would shift it.
	if len(s) >= 16 && (s[10] == 'T' || s[10] == ' ') {
		return s[:10] + " " + s[11:16]
	}
	return trunc(s, dateWidth)
}
