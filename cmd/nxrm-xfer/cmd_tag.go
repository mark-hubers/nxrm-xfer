package main

// The tag commands: list, get, create, delete, apply, unapply.
//
// Split from cmd_promote.go, which held all of this under a name that says
// promote - 300 of its 452 lines were tags, and a reader hunting the tag code
// had no reason to open it. The shared filter plumbing (filterFlags,
// previewOrStop, printMatches) stays with promote, where its header says so.
//
// apply and unapply carry the same danger as a promotion: a filter selects
// components server-side, so an empty filter would mean "every component in
// the repository". The same guard refuses it.

import (
	"context"
	"flag"
	"fmt"
	"sort"
	"strings"

	"github.com/mark-hubers/nxrm-xfer/internal/nexus"
	"github.com/mark-hubers/nxrm-xfer/internal/ui"
)

// tagUsage is the verb list, shared by "no verb" (an error, exit 2) and
// "tag -h" (help, exit 0) - the same text, radically different exit codes.
const tagUsage = "tag needs a subcommand:\n" +
	"               nxrm-xfer tag list\n" +
	"               nxrm-xfer tag get     TAGNAME\n" +
	"               nxrm-xfer tag create  TAGNAME [-Attribute k=v]\n" +
	"               nxrm-xfer tag delete  TAGNAME\n" +
	"               nxrm-xfer tag apply   TAGNAME -Repository R [filters]\n" +
	"               nxrm-xfer tag unapply TAGNAME -Repository R [filters]"

// runTag handles the tag subcommands.
func runTag(ctx context.Context, args []string) error {
	if len(args) == 0 {
		// Missing verb is BAD ARGUMENTS, not "something unexpected". This
		// returned a bare error before, so a script saw exit 1 and went
		// looking at the server - found by an outside review that typed the
		// discovery commands instead of reading the dispatch.
		return fmt.Errorf("%w: %s", errUsage, tagUsage)
	}
	// "tag -h" (any help spelling) used to fall through with "-h" AS THE
	// VERB, then die with "tag -h needs a tag name", exit 1 - the one
	// discovery move -AiHelp itself tells people to make, answered with an
	// error. Help before the verb is help.
	switch strings.ToLower(strings.TrimLeft(args[0], "-")) {
	case "h", "help":
		fmt.Println("   " + strings.ReplaceAll(tagUsage, "tag needs a subcommand:",
			"the tag subcommands - each lists its own flags with -h after the verb:"))
		return nil
	}
	sub, rest := args[0], args[1:]

	// The tag name is the first argument that is not a flag.
	tagName := ""
	if len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
		tagName, rest = rest[0], rest[1:]
	}

	fs := flag.NewFlagSet("tag "+sub, flag.ExitOnError)
	var c commonFlags
	var f filterFlags
	addCommon(fs, &c)
	addFilters(fs, &f)
	attrs := keyValueList{}
	fs.Var(&attrs, "Attribute", "tag attribute as key=value, repeatable")
	if err := parseCommand(fs, rest, &c); err != nil {
		return err
	}
	if c.jsonOut {
		return fmt.Errorf("%w: -Json is not supported for tag yet", errUsage)
	}

	if sub != "list" && tagName == "" {
		return fmt.Errorf("%w: tag %s needs a tag name, as in:  nxrm-xfer tag %s TAGNAME", errUsage, sub, sub)
	}
	// The mirror image: list takes no name, and swallowing one quietly is the
	// stray-argument failure noExtraArgs exists to refuse - bypassed here
	// because the positional was consumed before parsing. Someone typing
	// `tag list release-7` almost certainly meant `tag get release-7`.
	if sub == "list" && tagName != "" {
		return fmt.Errorf(
			"%w: tag list takes no tag name (got %q). To see one tag:  nxrm-xfer tag get %s",
			errUsage, tagName, tagName)
	}

	client, _, err := connect(ctx, c)
	if err != nil {
		return err
	}
	say(c.quiet, "   server : %s", c.server)
	say(c.quiet, "   as     : %s", describeIdentity(client))

	switch sub {
	case "list":
		return tagList(ctx, client)
	case "get":
		return tagGet(ctx, client, tagName)
	case "create":
		return tagCreate(ctx, client, c, tagName, attrs)
	case "delete":
		return tagDelete(ctx, client, c, tagName)
	case "apply", "unapply":
		return tagAssociate(ctx, client, sub, tagName, f, c)
	default:
		// errUsage, so this exits 2 like every other bad argument. Without it a
		// typo'd subcommand exited 1, which the contract reserves for "something
		// unexpected - server fault, network, a bug", and which tells a script
		// to go looking at the server. A misspelled word is not a server fault.
		return fmt.Errorf(
			"%w: unknown tag subcommand %q. Use list, get, create, delete, apply or unapply",
			errUsage, sub)
	}
}

func tagList(ctx context.Context, client *nexus.Client) error {
	tags, err := client.ListTags(ctx)
	if err != nil {
		return err
	}
	if len(tags) == 0 {
		fmt.Println("   no tags on this server")
		return nil
	}
	fmt.Printf("\n   %-44s %s\n", "Tag", "First created")
	fmt.Printf("   %-44s %s\n", strings.Repeat("-", 44), strings.Repeat("-", 20))
	for _, t := range tags {
		fmt.Printf("   %-44s %s\n", t.Name, ui.ShortDate(t.FirstCreat))
	}
	fmt.Printf("\n   %d tag(s)\n", len(tags))
	return nil
}

func tagGet(ctx context.Context, client *nexus.Client, name string) error {
	t, err := client.GetTag(ctx, name)
	if err != nil {
		return err
	}
	if t == nil {
		// Reported, not errored. "Does this tag exist" is a fair question and
		// the answer "no" is not a failure.
		fmt.Printf("   tag %q does not exist\n", name)
		return nil
	}
	fmt.Printf("   tag        : %s\n", t.Name)
	fmt.Printf("   created    : %s\n", ui.ShortDate(t.FirstCreat))
	fmt.Printf("   updated    : %s\n", ui.ShortDate(t.LastUpdate))
	// Sorted, so two runs print the same thing. Ranging a map reshuffles the
	// order every time, which makes a diff of two runs meaningless and looks
	// like something changed when nothing did.
	keys := make([]string, 0, len(t.Attributes))
	for k := range t.Attributes {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Printf("   %-10s : %v\n", k, t.Attributes[k])
	}
	return nil
}

func tagCreate(ctx context.Context, client *nexus.Client, c commonFlags,
	name string, attrs keyValueList) error {
	attributes := map[string]any{}
	for _, kv := range attrs {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			return fmt.Errorf("-Attribute %q is not key=value", kv)
		}
		attributes[strings.TrimSpace(k)] = strings.TrimSpace(v)
	}
	// Checked first so an existing tag reports plainly instead of surfacing as
	// a bare 400 from the server.
	existing, err := client.GetTag(ctx, name)
	if err != nil {
		return err
	}
	if existing != nil {
		return fmt.Errorf("tag %q already exists", name)
	}
	if c.dryRun {
		fmt.Printf("   -Dryrun: would create tag %q with %d attribute(s). "+
			"Nothing was changed.\n", name, len(attributes))
		return nil
	}
	if err := client.CreateTag(ctx, name, attributes); err != nil {
		return err
	}
	fmt.Printf("   -PASS-   created tag %q\n", name)
	return nil
}

func tagDelete(ctx context.Context, client *nexus.Client, c commonFlags,
	name string) error {
	// Look BEFORE deleting, with or without -Dryrun.
	//
	// A tag is a handle other things reach for - a promotion selects on it, a
	// pipeline waits on it. Knowing how many components carry it is the
	// difference between removing a label and quietly breaking a release step,
	// and it is one query.
	existing, err := client.GetTag(ctx, name)
	if err != nil {
		return err
	}
	if existing == nil {
		fmt.Printf("   tag %q does not exist. Nothing to delete.\n", name)
		return nil
	}

	carried, err := client.PreviewMatches(ctx, nexus.NewQuery().Tag(name))
	if err != nil {
		// Not fatal. The count is a courtesy and losing it must not block a
		// deletion the caller asked for - but say the count is unknown rather
		// than printing a zero that was never counted.
		fmt.Printf("   -WARNING- could not count what carries %q: %v\n", name, err)
	} else if len(carried) > 0 {
		fmt.Printf("   %d component(s) currently carry %q:\n", len(carried), name)
		printMatches(carried, c.quiet)
	}

	if c.dryRun {
		fmt.Printf("   -Dryrun: would delete tag %q. Nothing was changed.\n", name)
		return nil
	}

	if err := client.DeleteTag(ctx, name); err != nil {
		return err
	}
	// Said explicitly, because "delete a tag" sounds like it might remove the
	// artifacts carrying it, and it does not.
	fmt.Printf("   -PASS-   deleted tag %q. The components it was on are untouched.\n", name)
	return nil
}

func tagAssociate(ctx context.Context, client *nexus.Client, sub, tagName string, f filterFlags, c commonFlags) error {
	q, err := f.query()
	if err != nil {
		return err
	}
	// Strict for a real association, plain for the -Dryrun listing. Same
	// reasoning as promote: listing a whole repository is useful, tagging one
	// by accident is not.
	guard := q.MustNarrowBeyondRepository
	if c.dryRun {
		guard = q.MustNotBeEmpty
	}
	if err := guard("tagging"); err != nil {
		return fmt.Errorf("%w: %v", errUsage, err)
	}
	// Ask the server to finish before replying, so a pipeline that tags and
	// then immediately searches finds what it just tagged.
	q.Wait(true)

	say(c.quiet, "   %-8s: %s", sub, q.Describe())
	say(c.quiet, "   tag     : %s", tagName)

	verb := "tagged"
	if sub == "unapply" {
		verb = "untagged"
	}

	// Same race as promote, one step earlier in the chain: push writes the
	// component, and a -Name or -Group filter cannot select it until the index
	// has it. The dry run waits for the same reason it does in promote - a
	// preview that disagrees with the real run is not a preview.
	//
	// wait=true is already set above and is NOT enough. See the measurement in
	// cmd_promote.go - it governs the association, not the index.
	matches, err := previewOrStop(ctx, client, q, "changed", indexSettleWindow, c.quiet)
	if err != nil || matches == nil {
		return err
	}
	printMatches(matches, c.quiet)

	if c.dryRun {
		fmt.Printf("   -Dryrun: %d component(s) would be %s. Nothing was changed.\n",
			len(matches), verb)
		return nil
	}

	var res *nexus.TagResult
	if sub == "apply" {
		res, err = client.AssociateTag(ctx, tagName, q)
	} else {
		res, err = client.DisassociateTag(ctx, tagName, q)
	}
	if err != nil {
		return err
	}
	// As with promotion: report what the server said, or say that it said
	// nothing. Never print the preview count as if it were the result.
	if res == nil {
		fmt.Printf("   %s with %q. The server did not report a count;\n"+
			"   %d component(s) matched beforehand.\n", verb, tagName, len(matches))
		return nil
	}
	fmt.Printf("   %s %d component(s) with %q\n", verb, len(res.Components), tagName)
	return nil
}
