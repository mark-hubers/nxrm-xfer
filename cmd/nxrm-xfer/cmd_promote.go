package main

import (
	"context"
	"flag"
	"fmt"
	"strings"
	"time"

	"github.com/mark-hubers/nxrm-xfer/internal/nexus"
)

// THE SEARCH INDEX LAGS A WRITE, AND wait=true DOES NOT CLOSE THE GAP.
//
// MEASURED on the live server, run 33803557470, 2026-09-03, and reproduced on
// run 34626797021, 2026-09-11:
//
//	20:40:39.39  tag apply returned - sent with wait=true
//	20:40:39.52  promote -Dryrun -Tag <that tag>   ->  nothing matched
//	20:40:39.98  promote          -Tag <that tag>  ->  nothing matched, exit 0
//	20:41:01.16  tag list         -Tag <that tag>  ->  1 component
//
// 130 milliseconds after the association was confirmed, a tag-filtered search
// saw nothing. The same search saw the component 21.8 seconds later.
//
// query.go says wait=true means "a pipeline that tags and then immediately
// searches finds what it just tagged". That is what the flag was believed to
// buy and the server does not deliver it: wait governs the association work,
// not the index that promote selects through.
//
// The cost of believing it was the defect this tool has now been bitten by
// three times - an empty match and a completed move are indistinguishable from
// the exit code, so promote printed "nothing matched that filter", exited 0,
// and moved nothing. A silent no-op that reads as success.
//
// So a zero match straight after a write is treated as "not yet", not as "not
// there", until the window has actually elapsed. A wrong filter still fails -
// it just takes indexSettleWindow to say so, which is the right trade for a
// verb that cannot be undone by running it again.
const (
	// indexSettleWindow is the default ceiling. 60s because the measured lag
	// was 21.8s and nxrm-docker-promote, the bash tool that got this right
	// first, polls for a minute.
	indexSettleWindow = 60 * time.Second

	// indexPollInterval is how often the filter is re-asked while waiting.
	indexPollInterval = 3 * time.Second
)

// The promote command, and the filter plumbing it shares with cmd_tag.go.
//
// These are different in kind from push and pull. Those move bytes between a
// place you can see and a place you can query, so a mistake is visible and
// usually undoable. A staging move rearranges the server, affects whatever the
// filter happened to match, and cannot be undone by running it again.
//
// So the safety here is not decoration:
//
//	an empty filter is REFUSED, not warned about
//	-Dryrun lists exactly what would be affected, before anything happens
//	the filter is printed back before every mutating call
//	every mutating call previews first, even without -Dryrun
//
// The filter builder is modelled on the QueryBuilder in Sonatype's own Go
// client, which had the right idea. What is not modelled on it is the error
// handling: theirs returns success when the server returns 400.
//
// THE TAG NAME IS POSITIONAL, ON PURPOSE
//
//	nxrm-xfer tag apply release-7.4.1 -Repository staging -Group /com/foo
//
// An earlier draft used -Tag for both "the tag to apply" and "select things
// carrying this tag". Those are different jobs and one flag cannot do both -
// "tag everything that already has this tag" is a no-op wearing a costume. The
// name being positional leaves -Tag free to mean selection everywhere.

// keyValueList collects repeated -Attribute or -Filter flags.
type keyValueList []string

func (k *keyValueList) String() string { return strings.Join(*k, ",") }

func (k *keyValueList) Set(v string) error {
	if !strings.Contains(v, "=") {
		return fmt.Errorf("expected key=value, got %q", v)
	}
	*k = append(*k, v)
	return nil
}

// selectorFlags maps each search key that has its own flag to that flag.
// -Filter may not set these: see filterFlags.query.
var selectorFlags = map[string]string{
	"repository": "Repository",
	"group":      "Group",
	"name":       "Name",
	"version":    "Version",
	"tag":        "Tag",
	"format":     "Format",
}

// filterFlags are the component selectors shared by promotion and tagging.
type filterFlags struct {
	repository string
	group      string
	name       string
	version    string
	tag        string
	format     string
	extra      keyValueList

	// wholeRepository is the operator saying "yes, all of it". It is a
	// separate flag rather than an inferred condition so that meaning every
	// component in a repository is always something somebody TYPED.
	wholeRepository bool

	// allRepositories is the operator saying "yes, every repository on the
	// server". Kept separate from wholeRepository: those are different sizes
	// of mistake, and one flag must never authorise the other.
	allRepositories bool
}

func addFilters(fs *flag.FlagSet, f *filterFlags) {
	fs.StringVar(&f.repository, "Repository", "", "source repository to select from")
	fs.StringVar(&f.group, "Group", "",
		"component group. EXACT match, not a prefix - the full directory holding the component")
	fs.StringVar(&f.name, "Name", "",
		"component name - for a raw component this is the FULL stored path,\n"+
			"leading slash included, NOT the filename: /area/build/thing.txt.\n"+
			"The filename alone matches ZERO components, and a filter matching\n"+
			"nothing is not an error - the mutation happily moves nothing")
	fs.StringVar(&f.version, "Version", "", "component version")
	fs.StringVar(&f.tag, "Tag", "", "select only components already carrying this tag")
	fs.StringVar(&f.format, "Format", "", "repository format: raw, yum, maven2")
	fs.Var(&f.extra, "Filter",
		"any other filter as key=value, repeatable (for format-specific selectors)")
	fs.BoolVar(&f.wholeRepository, "WholeRepository", false,
		"operate on EVERY component in -Repository. Required when no other filter is given")
	fs.BoolVar(&f.allRepositories, "AllRepositories", false,
		"operate across EVERY repository on the server. Required when -Repository is omitted")
}

// query turns the flags into a filter.
func (f *filterFlags) query() (*nexus.Query, error) {
	q := nexus.NewQuery().
		Repository(f.repository).
		Group(f.group).
		Name(f.name).
		Version(f.version).
		Tag(f.tag).
		Format(f.format)
	if f.wholeRepository {
		q.ConfirmWholeRepository()
	}
	if f.allRepositories {
		q.ConfirmAllRepositories()
	}

	for _, kv := range f.extra {
		key, value, ok := strings.Cut(kv, "=")
		key = strings.TrimSpace(key)
		if !ok || key == "" {
			return nil, fmt.Errorf("-Filter %q is not key=value", kv)
		}
		// A -Filter for a key that has its own flag would silently REPLACE
		// that flag's value - a typed -Repository overridden by a Filter
		// line from a config file, on a command with no undo.
		if flagName, own := selectorFlags[strings.ToLower(key)]; own {
			return nil, fmt.Errorf("%w: -Filter %s=... is not allowed: use -%s, so the scope is never set twice",
				errUsage, key, flagName)
		}
		q.Set(key, strings.TrimSpace(value))
	}
	return q, nil
}

// runPromote moves components between repositories without re-uploading them.
func runPromote(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("promote", flag.ExitOnError)
	var c commonFlags
	var f filterFlags
	addCommon(fs, &c)
	addFilters(fs, &f)
	to := fs.String("To", "", "destination repository")
	indexWait := new(time.Duration)
	durationVar(fs, indexWait, "IndexWait", indexSettleWindow,
		"how long to let Nexus's search index catch up before believing a zero match, and before giving up on confirming the move")
	// OPT-IN, not default-on, and that is a deliberate retreat.
	//
	// Confirming the move is the right behaviour and it was written default-on
	// first. Every fake-server test in this repo then failed, because a fake
	// that answers the search endpoint from a fixed list cannot model a
	// component MOVING - so the confirmation waited out its window and the
	// promotion was reported as failed.
	//
	// That is not a test problem. It is the tests saying plainly that turning
	// this on flips the success contract of a verb that is already released and
	// already consumed by other workflows: a promotion that works today would
	// start exiting 4 wherever the caller's view of the server disagrees. That
	// is a decision for whoever owns those consumers, not a side effect of a
	// bug fix.
	//
	// So the capability ships reachable and the default stays put. The live
	// test passes -Verify, which is where it earns its keep.
	verify := fs.Bool("Verify", false,
		"after the move, confirm with the server that every matched component left the source and reached the destination. Exit 4 if not")
	if err := parseCommand(fs, args, &c); err != nil {
		return err
	}
	if *indexWait < 0 {
		return fmt.Errorf("%w: -IndexWait cannot be negative, got %s", errUsage, *indexWait)
	}
	if c.jsonOut {
		return fmt.Errorf("%w: -Json is not supported for promote yet", errUsage)
	}
	if *to == "" {
		return fmt.Errorf("%w: -To is required, which repository to promote into", errUsage)
	}

	client, _, err := connect(ctx, c)
	if err != nil {
		return err
	}

	q, err := f.query()
	if err != nil {
		return err
	}
	// Checked here as well as inside the client. This layer can name the flags;
	// the one inside the client protects any future caller.
	// The STRICT guard, except under -Dryrun. -Repository alone is the
	// documented way to LIST a repository (nxrm-xfer.md, "list what exists
	// first") and a disaster as a move, so the listing keeps working and only
	// the mutation is refused.
	guard := q.MustNarrowBeyondRepository
	if c.dryRun {
		guard = q.MustNotBeEmpty
	}
	if err := guard("a promotion"); err != nil {
		// A refused filter is a bad ARGUMENT, not an unexpected failure, so
		// it exits 2 like every other argument problem.
		return fmt.Errorf("%w: %v", errUsage, err)
	}

	say(c.quiet, "   server : %s", c.server)
	say(c.quiet, "   as     : %s", describeIdentity(client))
	say(c.quiet, "   promote: %s", q.Describe())
	say(c.quiet, "   into   : %s", *to)

	// THE DRY RUN WAITS TOO, and the first draft of this had it not waiting.
	//
	// The argument for skipping the wait is that a dry run has written nothing
	// for the index to be behind on, and that a minute of patience before
	// "your filter matches nothing" is a miserable way to learn about a typo.
	// Both true, and both beside the point.
	//
	// -Dryrun exists to answer "what would the real run do". A preview that
	// answers a question the real run would answer differently is not a
	// preview, it is a second opinion - and this specific disagreement is the
	// one that has cost the most time on this tool: the live test dry-ran a
	// promote 180ms after tagging, got "nothing matched", and reported PASS.
	//
	// So the wait is uniform, and -IndexWait 0 is there for anyone who wants
	// the fast answer and knows why.
	matches, err := previewOrStop(ctx, client, q, "moved", *indexWait, c.quiet)
	if err != nil || matches == nil {
		return err
	}
	printMatches(matches, c.quiet)

	if c.dryRun {
		fmt.Printf("   -Dryrun: %d component(s) would move to %s. Nothing was changed.\n",
			len(matches), *to)
		return nil
	}

	// -Verify needs to know what the destination held BEFORE the move: a
	// component already there cannot be told apart from one that arrived.
	var dstQ *nexus.Query
	var before []nexus.Component
	if *verify {
		if dstQ, err = f.query(); err != nil {
			return err
		}
		// Same filter, destination repository. Set overwrites, so this
		// re-points the query without disturbing the selectors.
		dstQ.Repository(*to)
		if before, err = client.PreviewMatches(ctx, dstQ); err != nil {
			return fmt.Errorf("checking what %s holds before the move: %w", *to, err)
		}
	}

	res, err := client.StagingMove(ctx, *to, q)
	if err != nil {
		return err
	}
	// The number the SERVER reported, or an honest admission that it did not.
	//
	// This used to fall back to len(matches) - the preview count, taken before
	// the move - whenever the server reported zero. So a move that moved
	// nothing printed "Promoted: 47 component(s)". The guard was backwards: a
	// parsed response reporting zero is the most important case to report
	// honestly, not the one to paper over.
	if res == nil {
		fmt.Printf("   Promoted into %s. The server did not report a count;\n"+
			"   %d component(s) matched beforehand.\n", *to, len(matches))
	} else {
		fmt.Printf("   Promoted: %d component(s) into %s\n", len(res.Components), *to)
	}

	// The server not reporting a count is the COMMON case on this estate, not
	// an edge one - measured on the live docker promote of 2026-08-31 and on
	// every raw promote since. So the line above is frequently the tool saying
	// "something happened, I cannot tell you what". Confirming it against the
	// server's own answer is what turns that into a result.
	if !*verify {
		return nil
	}
	return confirmMoved(ctx, client, q, dstQ, f.repository, *to, matches, before, *indexWait, c.quiet)
}

// previewOrStop lists what a filter matches, and reports plainly when nothing
// does.
//
// Every mutating command looks first, with or without -Dryrun. A promotion or a
// tag change cannot be judged from anything local - what it touches lives
// entirely on the server - so showing the list is the only way to know the
// filter was the one intended.
//
// A nil slice with a nil error means "nothing matched, stop here".
//
// A zero match is NOT believed immediately. See the indexSettleWindow comment
// at the top of this file: the search index lags a write by tens of seconds and
// wait=true does not close the gap, so the filter is re-asked until the window
// elapses. Which attempt won is REPORTED rather than swallowed, because that is
// the only way the lag stays a measurement instead of becoming folklore.
func previewOrStop(ctx context.Context, client *nexus.Client, q *nexus.Query, verb string, window time.Duration, quiet bool) ([]nexus.Component, error) {
	started := time.Now()
	for attempt := 1; ; attempt++ {
		matches, err := client.PreviewMatches(ctx, q)
		if err != nil {
			return nil, fmt.Errorf("checking what the filter matches: %w", err)
		}
		if len(matches) > 0 {
			if attempt > 1 {
				say(quiet, "   matched on attempt %d, after %s waiting for the search index",
					attempt, time.Since(started).Round(time.Second))
			}
			return matches, nil
		}
		if time.Since(started)+indexPollInterval > window {
			// Still not an error. An empty match that survived the window is
			// very likely a wrong filter, and saying so is more useful than a
			// bare zero - but the wait is named, so nobody re-diagnoses this
			// as index lag for a fourth time.
			if window > 0 {
				fmt.Printf("   nothing matched that filter in %s. Nothing was %s.\n",
					window.Round(time.Second), verb)
			} else {
				fmt.Printf("   nothing matched that filter. Nothing was %s.\n", verb)
			}
			return nil, nil
		}
		say(quiet, "   nothing matched yet - waiting %s for the search index (attempt %d)",
			indexPollInterval, attempt)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(indexPollInterval):
		}
	}
}

// confirmMoved asks the server whether the promotion landed: every moved
// component gone from the source, and each of them - by coordinates -
// present in the destination. Exit 0 from the move call proves none of this:
// nothing matched, an accepted-but-ignored move, and a lost component all
// look the same from outside.
//
// A component whose coordinates were already in the destination (before)
// cannot be confirmed - its arrival and its earlier copy look identical - so
// it fails verification rather than passing on the earlier copy.
//
// Both answers come from the search index, so both poll until window
// elapses. A move that has not appeared yet and one that never happened are
// the same observation until then.
func confirmMoved(ctx context.Context, client *nexus.Client, srcQ, dstQ *nexus.Query,
	src, dst string, moved, before []nexus.Component, window time.Duration, quiet bool) error {
	want := componentKeys(moved)
	already := 0
	for k := range componentKeys(before) {
		if want[k] {
			delete(want, k)
			already++
		}
	}
	total := len(want) + already

	started := time.Now()
	leftSource := false
	arrived := 0
	for {
		if !leftSource {
			still, err := client.PreviewMatches(ctx, srcQ)
			if err != nil {
				return fmt.Errorf("checking whether it left %s: %w", src, err)
			}
			leftSource = len(still) == 0
		}
		if leftSource && arrived < len(want) {
			there, err := client.PreviewMatches(ctx, dstQ)
			if err != nil {
				return fmt.Errorf("checking whether it reached %s: %w", dst, err)
			}
			arrived = countPresent(want, there)
		}
		if leftSource && arrived >= len(want) {
			break
		}
		if time.Since(started)+indexPollInterval > window {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(indexPollInterval):
		}
	}

	// Name WHICH check failed: the causes differ.
	switch {
	case !leftSource:
		return fmt.Errorf("%w: promote reported success but the components are STILL IN %s after %s - the server accepted the move and did not perform it",
			errVerifyFailed, src, window.Round(time.Second))
	case arrived < len(want):
		return fmt.Errorf("%w: the components LEFT %s but only %d of %d appeared in %s within %s - the move lost components or went somewhere unexpected",
			errVerifyFailed, src, arrived, len(want), dst, window.Round(time.Second))
	case already > 0:
		return fmt.Errorf("%w: %d of %d component(s) were already in %s before the move, with the same coordinates - their arrival cannot be confirmed",
			errVerifyFailed, already, total, dst)
	}
	say(quiet, "   verified: %d gone from %s, %d present in %s (after %s)",
		total, src, arrived, dst, time.Since(started).Round(time.Second))
	return nil
}

// componentKey identifies a component by what a move keeps: format and
// coordinates. The fields are joined with a byte none of them can contain,
// so a group/name split cannot collide with a name holding a slash.
func componentKey(c nexus.Component) string {
	return strings.Join([]string{c.Format, c.Group, c.Name, c.Version}, "\x00")
}

// componentKeys is the set of keys in cs; a component listed twice counts once.
func componentKeys(cs []nexus.Component) map[string]bool {
	keys := make(map[string]bool, len(cs))
	for _, c := range cs {
		keys[componentKey(c)] = true
	}
	return keys
}

// countPresent is how many of want appear in have.
func countPresent(want map[string]bool, have []nexus.Component) int {
	n := 0
	for k := range componentKeys(have) {
		if want[k] {
			n++
		}
	}
	return n
}

// printMatches lists what a filter selected.
func printMatches(matches []nexus.Component, quiet bool) {
	if quiet {
		return
	}
	fmt.Println()
	fmt.Printf("   %-28s %-8s %s\n", "Repository", "Format", "Component")
	fmt.Printf("   %-28s %-8s %s\n", strings.Repeat("-", 28),
		strings.Repeat("-", 8), strings.Repeat("-", 40))
	// Bounded, because a filter that matched thousands is exactly the case
	// where the list must not scroll the summary off the screen. The count is
	// reported either way.
	const show = 25
	for i, m := range matches {
		if i == show {
			fmt.Printf("   ... and %d more\n", len(matches)-show)
			break
		}
		fmt.Printf("   %-28s %-8s %s\n", m.Repository, m.Format, m.Coordinates())
	}
	fmt.Println()
}
