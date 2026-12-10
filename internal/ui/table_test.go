package ui

import (
	"strings"
	"testing"
	"time"
	_ "time/tzdata" // so the zone test can never skip itself
)

type buf struct{ strings.Builder }

func (b *buf) WriteString(s string) (int, error) { return b.Builder.WriteString(s) }

// The one thing the table must never do: make two different hashes look the
// same. Both checksum columns must truncate identically.
func TestDifferentHashesNeverLookIdentical(t *testing.T) {
	var b buf
	Table{
		ActLabel: "Upload?", LocalCol: "Local_Hash", RemoteCol: "Nexus_Hash",
		Rows: []Row{{
			Act:        true,
			LocalHash:  "515a0bad5a9ce1ccc04c8597ece5c6cf",
			RemoteHash: "515a0bad5FFFFFFFFFFFFFFFFFFFFFFF", // same first 9
			Bytes:      63, To: "a/b/thing.txt",
		}},
	}.Render(&b)

	out := b.String()
	// They share the first 9 characters, so the truncation marker is what makes
	// the reader look further rather than trusting the column.
	if !strings.Contains(out, "~") {
		t.Error("a truncated hash is not marked, so a cut value can pass for a whole one")
	}
}

func TestEmptyTablePrintsNothing(t *testing.T) {
	var b buf
	Table{ActLabel: "Upload?", LocalCol: "L", RemoteCol: "R"}.Render(&b)
	if b.String() != "" {
		t.Errorf("an empty table printed %q - a heading over no rows reads like a failure", b.String())
	}
}

func TestMissingHashShowsNA(t *testing.T) {
	var b buf
	Table{
		ActLabel: "Download?", LocalCol: "Target_Hash", RemoteCol: "Nexus_Hash",
		Rows: []Row{{Act: true, RemoteHash: "692c04d78a", Bytes: 95, To: "x.jar"}},
	}.Render(&b)
	if !strings.Contains(b.String(), "NA") {
		t.Error("an absent local hash did not render as NA")
	}
}

// Paths are shown IN FULL, both of them.
//
// This test used to assert the opposite - that a long path was truncated and
// only the filename survived. That was wrong, and it is the reason this exists:
// an asset path on its own does not say which repository it came from, and it
// says nothing whatsoever about where the bytes actually landed. Those are the
// two facts someone reading this output needs.
func TestBothPathsAreShownInFull(t *testing.T) {
	var b buf
	const from = "raw-hosted/team/testing-area/org/example/demo-test/maven-upload-test/1.0.0-20260821/the-actual-file.jar"
	const to = "/Users/someone/a/deep/local/directory/that/keeps/going/the-actual-file.jar"
	Table{
		ActLabel: "Download?", LocalCol: "L", RemoteCol: "R",
		FromLabel: "from nexus", ToLabel: "to   local",
		Rows: []Row{{Act: true, Bytes: 1, From: from, To: to}},
	}.Render(&b)

	out := b.String()
	for _, want := range []string{from, to} {
		if !strings.Contains(out, want) {
			t.Errorf("path was not shown in full:\n want %s\n got  %s", want, out)
		}
	}
	// Labelled, so there is no doubt which of the two is the source.
	for _, want := range []string{"from nexus", "to   local"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing label %q in:\n%s", want, out)
		}
	}
}

// Both timestamps, formatted the same way.
//
// A local time carrying seconds got truncated with a marker and read as an
// error sitting beside a clean remote one. Two date columns are only
// comparable if they look alike.
func TestBothTimestampsRenderIdentically(t *testing.T) {
	var b buf
	Table{
		ActLabel: "Download?", LocalCol: "L", RemoteCol: "R",
		LocalDateCol: "Target_Modified", RemoteDateCol: "Nexus_Modified",
		Rows: []Row{{
			Act:           false,
			LocalModified: "2026-08-23 18:23",         // already formatted
			NexusModified: "2026-08-21T21:15:34.123Z", // ISO from Nexus
			Bytes:         95,
		}},
	}.Render(&b)

	// The expected Nexus value is COMPUTED, not written down. Nexus sends UTC
	// and the column shows local time, so a hardcoded string would only pass in
	// whatever zone it was written in.
	nexusUTC, err := time.Parse(time.RFC3339, "2026-08-21T21:15:34.123Z")
	if err != nil {
		t.Fatal(err)
	}
	wantNexus := nexusUTC.Local().Format("2006-01-02 15:04")

	out := b.String()
	for _, want := range []string{"Target_Modified", "Nexus_Modified",
		"2026-08-23 18:23", wantNexus} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	// Neither may carry a truncation marker: that is what made them look
	// different when they were formatted differently.
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "2026-") && strings.Contains(line, "~") {
			t.Errorf("a timestamp was truncated: %q", line)
		}
	}
}

// A file not on disk yet has no local timestamp, and NA is the honest answer.
func TestAbsentLocalTimestampIsNA(t *testing.T) {
	var b buf
	Table{
		ActLabel: "Download?", LocalCol: "L", RemoteCol: "R",
		Rows: []Row{{Act: true, NexusModified: "2026-08-21T21:15:34Z", Bytes: 1}},
	}.Render(&b)
	if !strings.Contains(b.String(), "NA") {
		t.Errorf("no local timestamp did not render as NA:\n%s", b.String())
	}
}

// The row itself stays narrow. Moving the paths onto their own lines was what
// made room for a second date column - if a row grows back past a normal
// terminal width, that trade has been quietly undone.
func TestRowLineStaysNarrow(t *testing.T) {
	var b buf
	Table{
		ActLabel: "Download?", LocalCol: "Target_Hash", RemoteCol: "Nexus_Hash",
		LocalDateCol: "Target_Modified", RemoteDateCol: "Nexus_Modified",
		FromLabel: "from nexus", ToLabel: "to   local",
		Rows: []Row{{
			Act: true, LocalHash: "515a0bad5a9ce1cc", RemoteHash: "692c04d78a9ce1cc",
			LocalModified: "2026-08-23 18:23", NexusModified: "2026-08-21T21:15:34Z",
			Bytes: 123456789,
			From:  "a-very-long-repository-name/and/quite/a/deep/asset/path/file.jar",
			To:    "/an/equally/long/local/destination/path/file.jar",
		}},
	}.Render(&b)

	for _, line := range strings.Split(b.String(), "\n") {
		// Only the table rows are bounded. The path lines are deliberately as
		// long as the path really is.
		if strings.Contains(line, "123456789") && len(line) > 80 {
			t.Errorf("row line is %d chars, wider than a standard terminal: %q", len(line), line)
		}
	}
}

func TestSummaryReportsBytesNotMoved(t *testing.T) {
	s := Summary{Verb: "Downloaded", Count: 1, Bytes: 95, Skipped: 3, SkipBytes: 1572864}
	out := s.String()
	if !strings.Contains(out, "not moved") {
		t.Error("the summary does not report what comparing first saved - the point of the tool")
	}
	// Two decimals below ten, one below a hundred, none above. The precision
	// shrinks as the number grows, which is how sizes are actually read.
	if !strings.Contains(out, "1.50 MB") {
		t.Errorf("bytes not humanised: %q", out)
	}
}

func TestSummaryHidesZeroFailures(t *testing.T) {
	// A run with nothing wrong must not display counters at zero, or the ones
	// that matter stop standing out.
	clean := Summary{Verb: "Uploaded", Count: 2, Bytes: 10}.String()
	if strings.Contains(clean, "Failed:") || strings.Contains(clean, "Refused") {
		t.Errorf("a clean run showed zero counters: %q", clean)
	}
	bad := Summary{Verb: "Uploaded", Failed: 1, Refused: 2}.String()
	if !strings.Contains(bad, "Failed: 1") || !strings.Contains(bad, "Refused: 2") {
		t.Errorf("real failures were not shown: %q", bad)
	}
}

// A UTC timestamp from Nexus is shown in LOCAL time.
//
// This is the bug the live test caught: a file pushed seconds earlier read as
// "local 18:30, nexus 23:30" because one column was local and the other UTC.
// Two timestamps side by side are worthless if they are in different zones.
func TestNexusTimestampIsConvertedToLocalTime(t *testing.T) {
	// The zone is PINNED, not taken from the machine.
	//
	// This used to build `want` with the same time.Local the code uses, so on
	// a UTC machine - which is what CI runs on - deleting the conversion left
	// both sides agreeing and the test passing. The only assertion that could
	// detect the bug sat behind an `if offset != 0` that UTC skips.
	// time/tzdata is imported below, so this cannot fail for a missing zone
	// database - which is exactly the environment (Alpine, scratch CI) where
	// the regression this test guards would otherwise go unwatched. A test
	// that skips itself where it matters most is not a guard.
	chicago, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Fatalf("zone lookup failed despite embedded tzdata: %v", err)
	}
	restore := displayZone
	displayZone = chicago
	defer func() { displayZone = restore }()

	const iso = "2026-08-21T21:15:34.123Z"

	// 21:15 UTC is 16:15 in Chicago. Written out rather than computed, so the
	// expectation cannot be derived from the code under test.
	const want = "2026-08-21 16:15"
	if got := shortDate(iso); got != want {
		t.Errorf("shortDate(%q) = %q, want %q", iso, got, want)
	}
	if strings.Contains(shortDate(iso), "21:15") {
		t.Error("the UTC wall time survived, so no conversion took place")
	}
}

// A timestamp the caller already formatted is local time already, and must be
// left alone. Re-parsing it without a zone would shift it a second time.
func TestAlreadyFormattedLocalTimeIsNotShifted(t *testing.T) {
	const local = "2026-08-23 18:23"
	if got := shortDate(local); got != local {
		t.Errorf("shortDate(%q) = %q, want it unchanged", local, got)
	}
}
