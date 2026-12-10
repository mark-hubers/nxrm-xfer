package xfer

import (
	"strings"
	"testing"
)

// A download with no MD5 is verified against the SIZE Nexus reported.
//
// Found by review: when the server offered no checksum the .part file was
// renamed into place with no check at all, so a truncated transfer was
// published as a complete file. Truncation is the failure that actually
// happens on a large download.
//
// Size is a weaker check than a checksum and a far better one than nothing.
func TestNoChecksumFallsBackToSize(t *testing.T) {
	for name, c := range map[string]struct {
		reported int64
		written  int64
		wantFail bool
		wantWord string
	}{
		"size matches":        {reported: 1000, written: 1000, wantFail: false, wantWord: "size matched"},
		"truncated transfer":  {reported: 1000, written: 400, wantFail: true, wantWord: "size mismatch"},
		"longer than claimed": {reported: 1000, written: 1200, wantFail: true, wantWord: "size mismatch"},
		"no size either":      {reported: 0, written: 400, wantFail: false, wantWord: "not verified"},
	} {
		got := describeUnverified(c.reported, c.written)
		if got.failed != c.wantFail {
			t.Errorf("%s: failed=%v, want %v", name, got.failed, c.wantFail)
		}
		if !strings.Contains(got.reason, c.wantWord) {
			t.Errorf("%s: reason %q does not contain %q", name, got.reason, c.wantWord)
		}
	}
}
