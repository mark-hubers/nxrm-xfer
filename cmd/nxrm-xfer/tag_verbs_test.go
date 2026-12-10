package main

import (
	"net/http"
	"testing"
)

// UNAPPLY had no test at all until 2026-08-27, while APPLY had six.
//
// That asymmetry is the wrong way round. apply adds a label; unapply REMOVES
// one, and a tag is what a release process searches on. Unapply the wrong set
// and the components are still there, still correct, and no longer findable by
// the thing that was about to promote them - a failure that looks like nothing
// at all until a release comes up empty.
//
// The empty-filter guard is the same one promote has, for the same reason: an
// unapply with no filter reaches every component the tag is on.
func TestTagUnapplyRefusesAnEmptyFilterAndSendsNothing(t *testing.T) {
	bin := buildBinary(t)
	f := newFakeStaging(t, 3, 0)

	_, stderr, code := run(t, bin, nil, "tag", "unapply", "rel-1",
		"-RepoServerUrl", f.srv.URL, "-Anonymous")

	if code == exitOK {
		t.Errorf("an empty filter was accepted: %s", stderr)
	}
	if n := f.assocs.Load(); n != 0 {
		t.Errorf("an empty filter sent %d tag request(s); it must send none", n)
	}
}

// The positive control, and it checks the METHOD rather than the count.
//
// apply and unapply reach the SAME endpoint and differ only by POST vs DELETE.
// A count-only assertion passes just as happily against a bug that made
// unapply associate - the exact opposite of the request - because both answers
// are 200 and both increment the same counter. Nothing else in the suite would
// catch that.
func TestTagUnapplyDisassociatesRatherThanAssociating(t *testing.T) {
	bin := buildBinary(t)
	f := newFakeStaging(t, 2, 0)

	_, stderr, code := run(t, bin, nil, "tag", "unapply", "rel-1",
		"-RepoServerUrl", f.srv.URL,
		"-Repository", "src", "-Version", "1.2.3", "-Anonymous")

	if code != exitOK {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if n := f.assocs.Load(); n != 1 {
		t.Fatalf("sent %d tag request(s), want 1", n)
	}
	got, _ := f.lastAssocMethod.Load().(string)
	if got != http.MethodDelete {
		t.Errorf("unapply used %s; it must DELETE the association, not %s it",
			got, http.MethodPost)
	}
}

// APPLY must still POST. The mirror of the test above.
//
// Without this, a fix that made everything DELETE would satisfy the unapply
// test and break apply silently, in the same endpoint, with the same 200.
func TestTagApplyAssociatesRatherThanDisassociating(t *testing.T) {
	bin := buildBinary(t)
	f := newFakeStaging(t, 2, 0)

	_, stderr, code := run(t, bin, nil, "tag", "apply", "rel-1",
		"-RepoServerUrl", f.srv.URL,
		"-Repository", "src", "-Version", "1.2.3", "-Anonymous")

	if code != exitOK {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	got, _ := f.lastAssocMethod.Load().(string)
	if got != http.MethodPost {
		t.Errorf("apply used %s, want POST", got)
	}
}

// tag list is READ-ONLY and must stay that way.
//
// It had no test. The risk is not that listing breaks loudly - it is that a
// refactor sharing code with apply or delete makes the read path mutate
// something. Listing is the one tag verb somebody runs casually to see what
// is there, so it is the one that must never change anything.
func TestTagListMutatesNothing(t *testing.T) {
	bin := buildBinary(t)
	f := newFakeStaging(t, 2, 0)

	_, stderr, code := run(t, bin, nil, "tag", "list",
		"-RepoServerUrl", f.srv.URL, "-Anonymous")

	if code != exitOK {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if n := f.assocs.Load(); n != 0 {
		t.Errorf("tag list sent %d associate request(s)", n)
	}
	if n := f.deletes.Load(); n != 0 {
		t.Errorf("tag list sent %d delete request(s)", n)
	}
	if n := f.moves.Load(); n != 0 {
		t.Errorf("tag list sent %d move request(s)", n)
	}
}
