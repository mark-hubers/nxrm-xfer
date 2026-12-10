package nexus

import (
	"fmt"
	"net/url"
	"sort"
	"strings"
)

// Query builds the component filter shared by search, tagging and staging.
//
// THE SHAPE IS BORROWED FROM SONATYPE'S OWN GO CLIENT
//
// gonexus has a QueryBuilder for exactly this and the idea is a good one: the
// staging and tag endpoints take the same large set of optional filters, and
// assembling them by hand at each call site is how one of them ends up subtly
// different from the others.
//
// What is NOT borrowed is what happens with an empty one. Their builder is
// happy to produce nothing, and the endpoints treat "no filter" as "everything"
// - so a staging move with a forgotten flag moves an entire repository, and a
// staging delete with one empties it. Empty is refused here instead. See
// MustNotBeEmpty.
type Query struct {
	values url.Values

	// wholeRepositoryOK records that the caller has EXPLICITLY said it means
	// every component in the repository. It is deliberately not a url.Values
	// entry: it is a statement of intent by the operator, never sent to the
	// server, and it must not be settable by a stray -Filter key.
	wholeRepositoryOK bool

	// allRepositoriesOK is the same statement of intent for SERVER-WIDE scope:
	// no -Repository at all. Separate from wholeRepositoryOK because they are
	// different sizes of mistake - one repository, versus every repository -
	// and confirming one must never confirm the other.
	allRepositoriesOK bool
}

// ConfirmWholeRepository records that operating on EVERY component in the
// repository is intended. It is what -WholeRepository sets, and the only way
// past MustNarrowBeyondRepository. Nothing infers it.
func (q *Query) ConfirmWholeRepository() *Query {
	q.wholeRepositoryOK = true
	return q
}

// ConfirmAllRepositories records that operating SERVER-WIDE - across every
// repository with a match - is intended. It is what -AllRepositories sets.
func (q *Query) ConfirmAllRepositories() *Query {
	q.allRepositoriesOK = true
	return q
}

// hasSelector reports whether this key was actually set to a non-empty value.
// Set() drops empty values, so presence in the map IS the answer.
func (q *Query) hasSelector(key string) bool {
	return q.values.Get(key) != ""
}

// NewQuery starts an empty filter.
func NewQuery() *Query {
	return &Query{values: url.Values{}}
}

// Set records one filter. An empty value is ignored, so callers can pass
// optional flags straight through without checking each one first.
func (q *Query) Set(key, value string) *Query {
	if key == "" || value == "" {
		return q
	}
	q.values.Set(key, value)
	return q
}

// The named filters. These exist rather than only Set so a typo in a common
// filter name is a compile error instead of a query that silently matches
// everything.

// Repository limits the query to one repository.
func (q *Query) Repository(name string) *Query { return q.Set("repository", name) }

// Group limits by component group.
//
// Nexus expects a LEADING SLASH here. The PowerShell adds one explicitly, and a
// group without it matches nothing rather than failing, so it is normalised
// here instead of being left to each caller.
func (q *Query) Group(group string) *Query {
	if group == "" {
		return q
	}
	return q.Set("group", "/"+strings.Trim(group, "/"))
}

// Name limits by component name.
func (q *Query) Name(name string) *Query { return q.Set("name", name) }

// Version limits by component version.
func (q *Query) Version(v string) *Query { return q.Set("version", v) }

// Tag limits to components carrying a tag.
func (q *Query) Tag(tag string) *Query { return q.Set("tag", tag) }

// Format limits by repository format: raw, yum, maven2 and so on.
func (q *Query) Format(f string) *Query { return q.Set("format", f) }

// Wait asks the server to finish the work before responding.
//
// Nexus defaults this to true. It is set explicitly because the difference
// matters: with wait=false a tag association returns before it is searchable,
// and a pipeline that tags and then immediately queries finds nothing.
func (q *Query) Wait(wait bool) *Query {
	return q.Set("wait", fmt.Sprintf("%t", wait))
}

// IsEmpty reports whether any filter was set.
//
// "wait" does not count. It controls the response, not what is matched, so a
// query carrying only wait still selects everything.
func (q *Query) IsEmpty() bool {
	for k := range q.values {
		if k == "wait" {
			continue
		}
		// Only a selector the server HONOURS counts. An unrecognised key does
		// not restrict anything, so treating it as a filter would mean the
		// guard passes while the request matches everything.
		if isKnownSelector(k) {
			return false
		}
	}
	return true
}

// MustNotBeEmpty refuses a query that selects everything.
//
// This is the guard that the operation cannot be allowed to skip. staging move
// and tag association with no filter apply to the entire repository, and the
// server will do it without complaint. The failure mode is not an error - it is
// a successful operation on the wrong scale, discovered later.
func (q *Query) MustNotBeEmpty(what string) error {
	if unknown := q.UnknownSelectors(); len(unknown) > 0 {
		// Named before the emptiness message, because this is the more
		// surprising failure: the caller believes they filtered.
		return fmt.Errorf(
			"%s: Nexus does not filter on %s.\n"+
				"            An unrecognised selector is IGNORED by the server, so the\n"+
				"            request would apply to everything. Check the spelling, or use\n"+
				"            a format-specific name like maven.groupId or docker.imageName",
			what, strings.Join(unknown, ", "))
	}
	if q.IsEmpty() {
		return fmt.Errorf(
			"%s with no filter would apply to EVERY component in scope.\n"+
				"            Give at least one of -Repository, -Group, -Name, -Version, -Tag or -Format",
			what)
	}
	return nil
}

// SelectsWholeRepository reports whether the only thing narrowing this query is
// the repository itself - so it matches every component in that repository.
//
// -Repository is REQUIRED on a promotion, so it is present on every query the
// guard ever sees. Counting it as "a filter" meant the empty-filter guard could
// never fire on the most likely mistake, which is the one this whole design
// exists to stop.
func (q *Query) SelectsWholeRepository() bool {
	seenRepository := false
	for k := range q.values {
		if k == "wait" {
			continue
		}
		if !isKnownSelector(k) {
			continue
		}
		if k != "repository" {
			return false
		}
		seenRepository = true
	}
	return seenRepository
}

// MustNarrowBeyondRepository is the guard for a MUTATION.
//
// It is stricter than MustNotBeEmpty, and the difference is the whole point:
// -Repository alone is a legitimate way to LIST a repository (the -Dryrun
// listing in nxrm-xfer.md relies on it), and a catastrophic way to MOVE one.
// Listing and moving were never separated, so one missing flag stood between
// them. This is the separation.
//
// Measured 2026-08-29 against a fake Nexus: promote -Repository src -To dest
// with no other filter listed and moved every component, exit 0. The tool's own
// -AiHelp promises "Refuses an empty filter: it would move the whole
// repository" - which is exactly what it did.
func (q *Query) MustNarrowBeyondRepository(what string) error {
	if err := q.MustNotBeEmpty(what); err != nil {
		return err
	}

	// NO -Repository AT ALL IS THE WIDER HOLE, AND IT WAS MISSED FIRST TIME.
	//
	// The morning's fix caught "-Repository and nothing else". It did not catch
	// "-Group and no -Repository", because -Group is a real filter and the
	// emptiness check passed. -Repository was never required, so
	//
	//     promote -Group /a/b -To dest
	//
	// built the query `group=/a/b` with no repository term and moved every
	// matching component ON THE WHOLE SERVER into dest. Verified 2026-08-29:
	// SelectsWholeRepository=false, MustNotBeEmpty=nil, guard=nil, accepted.
	//
	// Same family as the first bug, more reachable, and worse: that one was
	// bounded by one repository, this one is not bounded at all.
	if !q.hasSelector("repository") && !q.allRepositoriesOK {
		return fmt.Errorf(
			"%s with no -Repository is not scoped to ANY repository, so it would\n"+
				"            apply across EVERY repository on the server that has a match.\n"+
				"            Give -Repository SRC, or pass -AllRepositories to state that you\n"+
				"            really do mean server-wide",
			what)
	}

	if q.SelectsWholeRepository() && !q.wholeRepositoryOK {
		return fmt.Errorf(
			"%s with -Repository as the ONLY filter would apply to EVERY component\n"+
				"            in that repository. Add -Group, -Name, -Version, -Tag, -Format or\n"+
				"            -Filter key=value to say which ones, or pass -WholeRepository to\n"+
				"            state that you really do mean all of them.\n"+
				"            -Dryrun with -Repository alone still lists everything, unchanged",
			what)
	}
	return nil
}

// Build renders the query string, sorted so two identical filters always
// produce the same URL. Stable URLs matter for logs and for caching.
func (q *Query) Build() string {
	keys := make([]string, 0, len(q.values))
	for k := range q.values {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, url.QueryEscape(k)+"="+url.QueryEscape(q.values.Get(k)))
	}
	return strings.Join(parts, "&")
}

// Describe renders the filter for a person, for the line printed before
// something irreversible happens. Sorted for the same reason as Build.
func (q *Query) Describe() string {
	keys := make([]string, 0, len(q.values))
	for k := range q.values {
		if k == "wait" {
			continue
		}
		keys = append(keys, k)
	}
	if len(keys) == 0 {
		return "(no filter - everything)"
	}
	sort.Strings(keys)

	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%s", k, q.values.Get(k)))
	}
	return strings.Join(parts, "  ")
}

// Selector names Nexus actually understands.
//
// # WHY AN ALLOWLIST GUARDS A SAFETY CHECK
//
// MustNotBeEmpty counted ANY key as a real filter. Nexus silently ignores query
// parameters it does not recognise, so a single mistyped selector - -Filter
// a misspelt "repository" (two letters swapped) - satisfied the guard and
// then matched
// everything. The mutating request went out unfiltered and the server reported
// success.
//
// That is worse than no guard: it reads as protected. A run with -Filter
// bogus=1 was measured walking the entire repository.
//
// So a key only counts as restrictive if the server is known to honour it.
var knownSelectors = map[string]bool{
	"repository": true, "group": true, "name": true, "version": true,
	"tag": true, "format": true, "prerelease": true, "keyword": true,
	"q": true, "md5": true, "sha1": true, "sha256": true, "sha512": true,
}

// knownSelectorPrefixes are the format-specific families: maven.groupId,
// docker.imageName, yum.architecture and so on. The list of leaves changes
// between Nexus versions; the prefixes do not.
var knownSelectorPrefixes = []string{
	"maven.", "npm.", "nuget.", "docker.", "yum.", "raw.", "pypi.",
	"rubygems.", "conan.", "conda.", "go.", "helm.", "p2.", "r.",
	"apt.", "cocoapods.", "composer.", "gitlfs.", "bower.",
}

// isKnownSelector reports whether Nexus will actually filter on this key.
func isKnownSelector(key string) bool {
	if knownSelectors[key] {
		return true
	}
	for _, p := range knownSelectorPrefixes {
		if strings.HasPrefix(key, p) && len(key) > len(p) {
			return true
		}
	}
	return false
}

// UnknownSelectors lists filter keys Nexus is not known to honour.
//
// Reported rather than silently dropped: a caller who typed one meant it, and
// telling them it was ignored is the difference between a fixable typo and an
// operation that quietly ran against everything.
func (q *Query) UnknownSelectors() []string {
	var unknown []string
	for k := range q.values {
		if k == "wait" {
			continue
		}
		if !isKnownSelector(k) {
			unknown = append(unknown, k)
		}
	}
	sort.Strings(unknown)
	return unknown
}
