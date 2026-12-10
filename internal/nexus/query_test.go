package nexus

import (
	"strings"
	"testing"
)

// The empty-filter guard.
//
// This is the most important test in the package. A staging move or a tag
// association with no filter applies to EVERY component in scope, and Nexus
// carries it out and reports success. The failure does not look like a failure -
// it looks like a very effective promotion, discovered later.
func TestEmptyQueryIsRefused(t *testing.T) {
	q := NewQuery()
	if !q.IsEmpty() {
		t.Error("a fresh query is not reported as empty")
	}
	err := q.MustNotBeEmpty("a promotion")
	if err == nil {
		t.Fatal("an empty filter was accepted")
	}
	// The message has to name the flags, or the reader knows only that
	// something is missing.
	for _, want := range []string{"EVERY component", "-Repository", "-Group", "-Tag"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("message does not mention %q: %v", want, err)
		}
	}
}

// wait is not a filter. It controls the response, not what is matched, so a
// query carrying only wait still selects everything.
func TestWaitAloneDoesNotCountAsAFilter(t *testing.T) {
	q := NewQuery().Wait(true)
	if !q.IsEmpty() {
		t.Error("wait=true was treated as a filter - that query still selects everything")
	}
	if err := q.MustNotBeEmpty("a promotion"); err == nil {
		t.Error("a query with only wait was accepted")
	}
}

// The positive control: a real filter must pass, or the guard is just a wall.
//
// "repository" belongs in this list and is NOT the whole-repository bug: for the
// plain emptiness check it genuinely is a real selector, and -Dryrun listing
// relies on that. What it must not do is satisfy the guard on a MUTATION - that
// is MustNarrowBeyondRepository, pinned below.
func TestAnyRealFilterIsAccepted(t *testing.T) {
	for name, q := range map[string]*Query{
		"repository": NewQuery().Repository("r"),
		"group":      NewQuery().Group("/a/b"),
		"name":       NewQuery().Name("thing"),
		"version":    NewQuery().Version("1.0.0"),
		"tag":        NewQuery().Tag("rc-1"),
		"format":     NewQuery().Format("raw"),
		"custom":     NewQuery().Set("maven.groupId", "com.example"),
	} {
		if q.IsEmpty() {
			t.Errorf("%s: a real filter was reported as empty", name)
		}
		if err := q.MustNotBeEmpty("x"); err != nil {
			t.Errorf("%s: a real filter was refused: %v", name, err)
		}
	}
}

// Empty values are ignored, so a caller can pass optional flags straight
// through without checking each one first. That is convenient AND the reason
// the guard above has to exist.
func TestEmptyValuesAreIgnored(t *testing.T) {
	q := NewQuery().Repository("").Group("").Name("").Tag("")
	if !q.IsEmpty() {
		t.Errorf("empty values were recorded as filters: %q", q.Build())
	}
}

// Nexus wants a leading slash on group. Without one it matches nothing rather
// than failing, so it is normalised instead of left to each caller.
func TestGroupGetsALeadingSlash(t *testing.T) {
	for _, in := range []string{"a/b", "/a/b", "/a/b/", "a/b/"} {
		got := NewQuery().Group(in).Build()
		if got != "group=%2Fa%2Fb" {
			t.Errorf("Group(%q) built %q, want the normalised /a/b", in, got)
		}
	}
}

func TestBuildIsStable(t *testing.T) {
	// Same filters, different call order, identical URL. Stable URLs matter for
	// logs and for comparing two runs.
	a := NewQuery().Repository("r").Group("/g").Tag("t").Build()
	b := NewQuery().Tag("t").Group("/g").Repository("r").Build()
	if a != b {
		t.Errorf("call order changed the query:\n %s\n %s", a, b)
	}
}

func TestBuildEscapesValues(t *testing.T) {
	// A group with a space or an ampersand would otherwise change the meaning
	// of the URL rather than the value of the filter.
	got := NewQuery().Name("a b&c=d").Build()
	if strings.Contains(got, " ") || strings.Count(got, "&") != 0 {
		t.Errorf("value was not escaped: %q", got)
	}
}

func TestDescribeIsForPeopleNotForURLs(t *testing.T) {
	d := NewQuery().Repository("staging").Tag("rc-1").Wait(true).Describe()
	for _, want := range []string{"repository=staging", "tag=rc-1"} {
		if !strings.Contains(d, want) {
			t.Errorf("Describe missing %q: %s", want, d)
		}
	}
	// wait is machinery, not a selector, so it does not belong in the line
	// printed before something irreversible.
	if strings.Contains(d, "wait") {
		t.Errorf("Describe mentions wait: %s", d)
	}
	if e := NewQuery().Describe(); !strings.Contains(e, "everything") {
		t.Errorf("an empty query does not describe itself as everything: %s", e)
	}
}

// -Repository ALONE MUST NOT BE ENOUGH TO MOVE OR TAG ANYTHING.
//
// Measured 2026-08-29 against a fake Nexus: promote -Repository src -To dest
// with no other filter moved every component and exited 0, while the tool's own
// -AiHelp promised "Refuses an empty filter: it would move the whole
// repository". -Repository is REQUIRED on a promotion, so counting it as the
// filter meant the guard could never fire on the mistake that actually happens.
func TestRepositoryAloneIsRefusedForAMutation(t *testing.T) {
	q := NewQuery().Repository("src")

	if !q.SelectsWholeRepository() {
		t.Fatal("-Repository alone was not recognised as selecting the whole repository")
	}
	if err := q.MustNotBeEmpty("x"); err != nil {
		t.Errorf("the plain emptiness check must still accept it (the -Dryrun listing): %v", err)
	}
	err := q.MustNarrowBeyondRepository("a promotion")
	if err == nil {
		t.Fatal("-Repository alone was ACCEPTED for a mutation - this is the whole-repository bug")
	}
	for _, want := range []string{"EVERY component", "-WholeRepository", "-Dryrun"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not mention %q, so it does not say how to proceed:\n%v", want, err)
		}
	}
}

// One more real filter beside -Repository and the mutation is allowed. Without
// this the guard would be a wall rather than a guard.
func TestRepositoryPlusAnyOtherFilterIsAccepted(t *testing.T) {
	for name, q := range map[string]*Query{
		"group":   NewQuery().Repository("src").Group("/a/b"),
		"name":    NewQuery().Repository("src").Name("/a/b/thing.txt"),
		"version": NewQuery().Repository("src").Version("1.0.0"),
		"tag":     NewQuery().Repository("src").Tag("rc-1"),
		"format":  NewQuery().Repository("src").Format("raw"),
		"custom":  NewQuery().Repository("src").Set("maven.groupId", "com.example"),
	} {
		if q.SelectsWholeRepository() {
			t.Errorf("%s: a narrowed query was reported as whole-repository", name)
		}
		if err := q.MustNarrowBeyondRepository("x"); err != nil {
			t.Errorf("%s: a narrowed mutation was refused: %v", name, err)
		}
	}
}

// The escape hatch works, and ONLY when it was explicitly asked for. Moving a
// whole repository stays possible - it just has to be something somebody typed.
func TestWholeRepositoryMustBeStatedNotInferred(t *testing.T) {
	if err := NewQuery().Repository("src").ConfirmWholeRepository().
		MustNarrowBeyondRepository("a promotion"); err != nil {
		t.Errorf("-WholeRepository did not permit the move: %v", err)
	}
	// It is intent, not a filter: it must never reach the server, where it
	// would be an unknown parameter Nexus silently ignores.
	if got := NewQuery().Repository("src").ConfirmWholeRepository().Build(); strings.Contains(got, "hole") {
		t.Errorf("the confirmation leaked into the query string: %q", got)
	}
	// And it must not rescue a query that has NO filter at all.
	if err := NewQuery().ConfirmWholeRepository().
		MustNarrowBeyondRepository("a promotion"); err == nil {
		t.Error("-WholeRepository was accepted with no -Repository at all")
	}
}

// A mistyped selector beside -Repository must NOT look like narrowing. This is
// the two known failures meeting: Nexus ignores the unknown key, so the query
// is whole-repository again, and the caller believes it filtered.
func TestAMistypedSelectorBesideRepositoryIsStillRefused(t *testing.T) {
	q := NewQuery().Repository("src").Set("respository", "src") //nolint:misspell // the deliberate typo this test exists for
	if err := q.MustNarrowBeyondRepository("a promotion"); err == nil {
		t.Fatal("a typo'd selector beside -Repository was accepted for a mutation")
	}
}

// NO -Repository AT ALL IS SERVER-WIDE, AND IT IS THE WIDER HOLE.
//
// The morning's guard caught "-Repository and nothing else". It did not catch
// "-Group and no -Repository": -Group is a real filter, so the emptiness check
// passed, and -Repository was never required. Verified 2026-08-29 before the
// fix - SelectsWholeRepository=false, MustNotBeEmpty=nil, the guard returned
// nil, and the query went out as `group=/a/b` with no repository term.
//
// Same family as the first bug and strictly worse. That one was bounded by one
// repository. This one is bounded by nothing.
func TestAMutationWithNoRepositoryIsRefused(t *testing.T) {
	for name, q := range map[string]*Query{
		"group":   NewQuery().Group("/a/b"),
		"name":    NewQuery().Name("/a/b/thing.txt"),
		"version": NewQuery().Version("1.0.0"),
		"tag":     NewQuery().Tag("rc-1"),
		"format":  NewQuery().Format("raw"),
		"custom":  NewQuery().Set("maven.groupId", "com.example"),
	} {
		err := q.MustNarrowBeyondRepository("a promotion")
		if err == nil {
			t.Errorf("%s: a server-wide mutation was ACCEPTED - it would apply "+
				"across every repository with a match", name)
			continue
		}
		for _, want := range []string{"EVERY repository", "-Repository", "-AllRepositories"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%s: the refusal does not mention %q:\n%v", name, want, err)
			}
		}
	}
}

// The escape hatch works, is separate from -WholeRepository, and never leaks
// into the query string.
func TestAllRepositoriesMustBeStatedAndIsNotWholeRepository(t *testing.T) {
	if err := NewQuery().Group("/a/b").ConfirmAllRepositories().
		MustNarrowBeyondRepository("a promotion"); err != nil {
		t.Errorf("-AllRepositories did not permit a server-wide move: %v", err)
	}

	// ONE CONFIRMATION MUST NEVER AUTHORISE THE OTHER. They are different sizes
	// of mistake: one repository, versus every repository on the server.
	if err := NewQuery().Group("/a/b").ConfirmWholeRepository().
		MustNarrowBeyondRepository("a promotion"); err == nil {
		t.Error("-WholeRepository authorised a SERVER-WIDE move")
	}
	if err := NewQuery().Repository("src").ConfirmAllRepositories().
		MustNarrowBeyondRepository("a promotion"); err == nil {
		t.Error("-AllRepositories authorised a WHOLE-REPOSITORY move")
	}

	if got := NewQuery().Group("/a/b").ConfirmAllRepositories().Build(); strings.Contains(got, "epositor") {
		t.Errorf("the confirmation leaked into the query string: %q", got)
	}
}

// An empty -Repository value must not count as scoping. Set() drops empty
// values, so `-Repository ""` leaves no repository term at all - which is the
// server-wide case wearing a scoped-looking command line.
func TestAnEmptyRepositoryValueDoesNotCountAsScoped(t *testing.T) {
	if err := NewQuery().Repository("").Group("/a/b").
		MustNarrowBeyondRepository("a promotion"); err == nil {
		t.Error("-Repository \"\" was treated as scoping the mutation")
	}
}
