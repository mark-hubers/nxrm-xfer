package nexus

import (
	"strings"
	"testing"
)

// An unrecognised selector must NOT satisfy the empty-filter guard.
//
// This was a real hole, found by three independent reviewers and confirmed by
// running it: `promote -Filter bogus=1` passed the guard and then walked the
// entire repository, exceeding a 600 second timeout. Nexus silently ignores
// query parameters it does not know, so the mutating request went out
// unfiltered and the server would have reported success.
//
// Worse than no guard, because it reads as protected.
func TestUnknownSelectorDoesNotSatisfyTheGuard(t *testing.T) {
	q := NewQuery().Set("bogus", "1")
	if !q.IsEmpty() {
		t.Error("an unrecognised key counted as a filter")
	}
	err := q.MustNotBeEmpty("a promotion")
	if err == nil {
		t.Fatal("a query with only an unrecognised key was accepted")
	}
	// The message must name the key, or a typo is invisible.
	if !strings.Contains(err.Error(), "bogus") {
		t.Errorf("error does not name the offending key: %v", err)
	}
}

// The failure this actually protects against: a typo in a real selector.
func TestTypoInARealSelectorIsCaught(t *testing.T) {
	for _, typo := range []string{"respository", "repositor", "Group ", "tags", "formats"} { //nolint:misspell // the typo IS the test: this guard exists because -Filter respository=x once matched everything
		q := NewQuery().Set(typo, "x")
		if err := q.MustNotBeEmpty("a promotion"); err == nil {
			t.Errorf("typo %q was accepted as a filter", typo)
		}
	}
}

// Positive control: every real selector still works, or the guard is a wall.
func TestKnownSelectorsAreAccepted(t *testing.T) {
	for _, key := range []string{
		"repository", "group", "name", "version", "tag", "format",
		"prerelease", "keyword", "q", "md5", "sha1", "sha256", "sha512",
	} {
		q := NewQuery().Set(key, "x")
		if q.IsEmpty() {
			t.Errorf("%q was not counted as a filter", key)
		}
		if err := q.MustNotBeEmpty("x"); err != nil {
			t.Errorf("%q was refused: %v", key, err)
		}
	}
}

// Format-specific families must keep working. The leaf names change between
// Nexus versions; the prefixes do not.
func TestFormatSpecificSelectorsAreAccepted(t *testing.T) {
	for _, key := range []string{
		"maven.groupId", "maven.artifactId", "maven.baseVersion",
		"docker.imageName", "docker.imageTag", "yum.architecture",
		"npm.scope", "nuget.id", "pypi.classifiers", "raw.directory",
	} {
		q := NewQuery().Set(key, "x")
		if err := q.MustNotBeEmpty("x"); err != nil {
			t.Errorf("%q was refused: %v", key, err)
		}
	}
}

// A bare prefix with no leaf is not a selector.
func TestBarePrefixIsNotASelector(t *testing.T) {
	for _, key := range []string{"maven.", "docker.", "yum."} {
		if isKnownSelector(key) {
			t.Errorf("%q was accepted as a selector", key)
		}
	}
}

// A mix of real and unknown is still refused. The real one might be doing the
// work, or it might not, and quietly dropping the unknown one leaves the caller
// believing they filtered on something they did not.
func TestAMixOfRealAndUnknownIsRefused(t *testing.T) {
	q := NewQuery().Repository("r").Set("bogus", "1")
	if q.IsEmpty() {
		t.Error("the real selector should still count")
	}
	if err := q.MustNotBeEmpty("a promotion"); err == nil {
		t.Error("an unknown key alongside a real one was ignored rather than reported")
	}
}

func TestUnknownSelectorsAreListedSorted(t *testing.T) {
	q := NewQuery().Set("zebra", "1").Set("apple", "2").Repository("r")
	got := q.UnknownSelectors()
	if len(got) != 2 || got[0] != "apple" || got[1] != "zebra" {
		t.Errorf("UnknownSelectors = %v, want [apple zebra]", got)
	}
}

// wait is machinery, not a selector, and must not appear as an unknown one.
func TestWaitIsNeitherSelectorNorUnknown(t *testing.T) {
	q := NewQuery().Wait(true)
	if len(q.UnknownSelectors()) != 0 {
		t.Errorf("wait was reported as unknown: %v", q.UnknownSelectors())
	}
	if !q.IsEmpty() {
		t.Error("wait alone counted as a filter")
	}
}
