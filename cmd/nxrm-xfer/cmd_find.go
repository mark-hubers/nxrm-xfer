package main

import (
	"context"
	"flag"
	"fmt"
	"path"
	"path/filepath"
	"strings"

	"github.com/mark-hubers/nxrm-xfer/internal/human"
	"github.com/mark-hubers/nxrm-xfer/internal/nexus"
)

// find answers "is this already on the server", for scripts.
//
// WHY NOT-FOUND HAS ITS OWN EXIT CODE
//
// The obvious choice is grep's: 0 found, 1 not found. It is wrong here, and the
// reason is worth stating because it is the whole value of the command.
//
//	if ! nxrm-xfer find -RepositoryName repo -Path thing.jar; then
//	   nxrm-xfer push ...          # "not there, so publish it"
//	fi
//
// If 1 meant both "not found" and "something went wrong", then an expired
// credential or a dead VPN reads as "not there" - and the script publishes a
// duplicate or overwrites a release. A wrong answer delivered confidently is
// worse than no answer.
//
// So 6 means the question was ASKED AND ANSWERED and the answer is no. Anything
// that prevented the question being answered keeps its own code: 3 for a
// credential, 2 for bad arguments, 1 for the unexpected. `if` still works in
// bash and in batch, because 6 is non-zero.

// runFind reports whether an asset or a folder of assets exists.
func runFind(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("find", flag.ExitOnError)
	commandUsage(fs, `find - ask whether a file or a folder is in Nexus. Moves nothing

   nxrm-xfer find REPO/PATH [-Recurse]
   nxrm-xfer find -RepositoryName REPO -Path PATH

      REPO    the repository on the server
      PATH    the file, or with -Recurse the folder, inside that repository

   Exit 0 means found. Exit 6 means asked and not there.

      nxrm-xfer find REPO/team/test/one.txt`)
	var c commonFlags
	addCommon(fs, &c)
	lookPath := fs.String("Path", "",
		"asset path, or a folder prefix with -Recurse. Always required")
	pattern := fs.String("Pattern", "",
		"match filenames like foo* or *.rpm. Implies -Recurse")
	recurse := fs.Bool("Recurse", false,
		"treat -Path as a folder and report anything underneath it")
	pos, err := parseCommandWithPositionals(fs, args, &c, 2)
	if err != nil {
		return err
	}
	// The short forms, same shapes as pull: find REPO PATH, or the merged
	// find REPO/PATH - unambiguous because a repository name can never
	// contain a slash. Flags still win; a differing duplicate is refused.
	if len(pos) > 0 {
		posRepo, posPath := "", ""
		if strings.Contains(pos[0], "/") {
			posRepo, posPath, _ = strings.Cut(pos[0], "/")
			if len(pos) > 1 {
				return fmt.Errorf(
					"%w: %q already carries the repository AND the path",
					errUsage, pos[0])
			}
		} else {
			if len(pos) == 1 {
				return fmt.Errorf(
					"%w: %q names a repository but no path.\n"+
						"            find REPO PATH   or   find REPO/PATH",
					errUsage, pos[0])
			}
			posRepo, posPath = pos[0], pos[1]
		}
		if posRepo == "" {
			return fmt.Errorf(
				"%w: %q starts with a slash - the repository name comes first,\n"+
					"            with no leading slash:  REPO/PATH", errUsage, pos[0])
		}
		if posPath == "" {
			return fmt.Errorf("%w: %q has nothing after the repository name", errUsage, pos[0])
		}
		if c.repo != "" && c.repo != posRepo {
			return fmt.Errorf(
				"%w: the repository was given twice and differently: -RepositoryName %q and %q",
				errUsage, c.repo, posRepo)
		}
		if *lookPath != "" && *lookPath != posPath {
			return fmt.Errorf(
				"%w: the path was given twice and differently: -Path %q and %q",
				errUsage, *lookPath, posPath)
		}
		c.repo, *lookPath = posRepo, posPath
	}
	// Reads default to anonymous when nothing was provided - see credentials().
	c.readDefaultsAnonymous = true
	// A pattern is inherently a search rather than a lookup, so it implies
	// -Recurse. Requiring both would be a flag people forget once and then
	// get an unhelpful "not found" from.
	if *pattern != "" {
		*recurse = true
	}
	if c.repo == "" {
		return fmt.Errorf("%w: -RepositoryName is required", errUsage)
	}
	// -Path is ALWAYS required, including with -Recurse.
	//
	// An empty prefix would walk the entire repository. The testing one
	// holds 70 components; a product repository holds tens of thousands,
	// and the result is a listing nobody reads produced by a page walk
	// nobody wanted. Naming a folder costs one flag.
	if *lookPath == "" {
		return fmt.Errorf(
			"%w: -Path is required. Name the folder to look in, for example\n"+
				"            -Path team/testing-area -Recurse",
			errUsage)
	}
	// Checked BEFORE any request. A bad pattern that only surfaces after a
	// full repository walk has wasted the walk.
	if *pattern != "" {
		if _, err := filepath.Match(*pattern, "probe"); err != nil {
			return fmt.Errorf("%w: -Pattern %q is not a valid pattern: %v",
				errUsage, *pattern, err)
		}
	}

	client, _, err := connect(ctx, c)
	if err != nil {
		return err
	}

	say(c.stdoutQuiet(), "   server : %s", c.server)
	say(c.stdoutQuiet(), "   as     : %s", describeIdentity(client))
	say(c.stdoutQuiet(), "   looking: %s/%s", c.repo, *lookPath)
	if *pattern != "" {
		say(c.stdoutQuiet(), "   pattern: %s", *pattern)
	}

	if *recurse {
		return findUnder(ctx, client, c, *lookPath, *pattern)
	}
	return findExact(ctx, client, c, *lookPath)
}

// findJSONVerdict emits the document and returns the same verdict the prose
// path returns - found is exit 0, absent is errNotFound (exit 6). The
// document goes out in BOTH cases, so a -Json consumer always has one to
// parse; only the exit code changes.
func findJSONVerdict(repo, path string, assets []nexus.Asset) error {
	if err := emitFindJSON(repo, path, assets); err != nil {
		return err
	}
	if len(assets) == 0 {
		return errNotFound
	}
	return nil
}

// findExact looks for one asset at a precise path.
func findExact(ctx context.Context, client *nexus.Client, c commonFlags, assetPath string) error {
	asset, err := client.FindAsset(ctx, c.repo, assetPath)
	if err != nil {
		// A lookup that FAILED is not a lookup that found nothing. This is the
		// distinction the whole command exists to preserve, so the error is
		// returned rather than being flattened into "no".
		return fmt.Errorf("looking for %s: %w", assetPath, err)
	}
	if c.jsonOut {
		var found []nexus.Asset
		if asset != nil {
			found = []nexus.Asset{*asset}
		}
		return findJSONVerdict(c.repo, assetPath, found)
	}
	if asset == nil {
		say(c.stdoutQuiet(), "   result : not found")
		return errNotFound
	}

	say(c.stdoutQuiet(), "   result : found")
	if !c.quiet {
		fmt.Printf("\n   %-10s %s\n", human.Size(asset.FileSize), asset.Path)
		if asset.Checksum.MD5 != "" {
			fmt.Printf("   %-10s md5 %s\n", "", asset.Checksum.MD5)
		}
		fmt.Println()
	}
	return nil
}

// findUnder reports everything beneath a folder prefix.
//
// Nexus has no folders. A folder "exists" exactly when something is stored
// under that prefix, which is why this is a listing rather than a lookup.
func findUnder(ctx context.Context, client *nexus.Client, c commonFlags, prefix, pattern string) error {
	assets, err := client.ListAssetsUnder(ctx, c.repo, prefix)
	if err != nil {
		return fmt.Errorf("looking under %s: %w", prefix, err)
	}

	// The pattern matches the FILENAME, not the whole path. "*.rpm" meaning
	// "any rpm anywhere under here" is what people expect; matching the full
	// path would need "*/*.rpm" and a count of the slashes.
	//
	// filepath.Match is the same matcher -Exclude uses, so a pattern behaves
	// identically wherever it appears in this tool.
	if pattern != "" {
		kept := assets[:0]
		for _, a := range assets {
			ok, err := filepath.Match(pattern, path.Base(a.Path))
			if err != nil {
				return fmt.Errorf("%w: -Pattern %q: %v", errUsage, pattern, err)
			}
			if ok {
				kept = append(kept, a)
			}
		}
		assets = kept
	}

	if c.jsonOut {
		return findJSONVerdict(c.repo, prefix, assets)
	}
	if len(assets) == 0 {
		if pattern != "" {
			say(c.stdoutQuiet(), "   result : nothing matched %s", pattern)
		} else {
			say(c.stdoutQuiet(), "   result : nothing under that path")
		}
		return errNotFound
	}

	var total int64
	for _, a := range assets {
		total += a.FileSize
	}
	say(c.stdoutQuiet(), "   result : found %d asset(s), %s", len(assets), human.Size(total))

	if !c.quiet {
		fmt.Println()
		const show = 50
		for i, a := range assets {
			if i == show {
				fmt.Printf("   ... and %d more\n", len(assets)-show)
				break
			}
			fmt.Printf("   %-10s %s\n", human.Size(a.FileSize), a.Path)
		}
		fmt.Println()
	}
	return nil
}
