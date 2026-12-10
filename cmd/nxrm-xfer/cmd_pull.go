package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/mark-hubers/nxrm-xfer/internal/nexus"
	"github.com/mark-hubers/nxrm-xfer/internal/xfer"
)

func runPull(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("pull", flag.ExitOnError)
	commandUsage(fs, `pull - download a file or a folder from Nexus

   nxrm-xfer pull REPO/PATH [LOCAL] [-Recurse] [-Dryrun]
   nxrm-xfer pull -RepositoryName REPO -RepositoryPathOrFile PATH [-LocalTarget LOCAL]

      REPO    the repository on the server
      PATH    the file, or with -Recurse the folder, inside that repository
      LOCAL   where to put it on this machine. Left out: the current folder

   Put your repository name where REPO is.

      nxrm-xfer pull REPO/team/test/one.txt
      nxrm-xfer pull REPO/team/test ./out -Recurse -Dryrun

   More, ready to paste: nxrm-xfer -Examples`)
	var c commonFlags
	addCommon(fs, &c)
	pathOrFile := fs.String("RepositoryPathOrFile", "", "asset path in the repository")
	localTarget := fs.String("LocalTarget", ".", "where to write")
	recurse := fs.Bool("Recurse", false, "treat the path as a folder and include subfolders")
	var exclude excludeList
	fs.Var(&exclude, "Exclude", "filename pattern to leave out, repeatable")
	pos, err := parseCommandWithPositionals(fs, args, &c, 3)
	if err != nil {
		return err
	}
	if err := checkPatterns(exclude); err != nil {
		return err
	}

	// The short forms, Mark's design 2026-09-02 - pull should be as easy as
	// curl:
	//
	//    pull REPO PATH [LOCAL]
	//    pull REPO/PATH [LOCAL]      the merged form. Unambiguous, because a
	//                                Nexus repository name can never contain
	//                                a slash - the first segment is always
	//                                the repository.
	//
	// LOCAL: an existing directory means "into it"; anything else is the
	// exact output filename, the way curl -o works. With -Recurse it is
	// always the target directory. Flags still work and still win: a
	// positional that collides with an explicit flag is refused rather than
	// silently outvoted.
	outFile := ""
	if len(pos) > 0 {
		posRepo, posPath, posLocal := "", "", ""
		first := pos[0]
		if strings.Contains(first, "/") {
			posRepo, posPath, _ = strings.Cut(first, "/")
			if len(pos) > 2 {
				return fmt.Errorf(
					"%w: %q already carries the repository AND the path - "+
						"give LOCAL as the one remaining argument, not two",
					errUsage, first)
			}
			if len(pos) == 2 {
				posLocal = pos[1]
			}
		} else {
			if len(pos) == 1 {
				return fmt.Errorf(
					"%w: %q names a repository but no path.\n"+
						"            pull REPO PATH   or   pull REPO/PATH",
					errUsage, first)
			}
			posRepo, posPath = first, pos[1]
			if len(pos) == 3 {
				posLocal = pos[2]
			}
		}
		if posRepo == "" {
			return fmt.Errorf(
				"%w: %q starts with a slash - the repository name comes first,\n"+
					"            with no leading slash:  REPO/PATH", errUsage, first)
		}
		if posPath == "" {
			return fmt.Errorf("%w: %q has nothing after the repository name", errUsage, first)
		}
		if c.repo != "" && c.repo != posRepo {
			return fmt.Errorf(
				"%w: the repository was given twice and differently: -RepositoryName %q and %q",
				errUsage, c.repo, posRepo)
		}
		if *pathOrFile != "" && *pathOrFile != posPath {
			return fmt.Errorf(
				"%w: the path was given twice and differently: -RepositoryPathOrFile %q and %q",
				errUsage, *pathOrFile, posPath)
		}
		c.repo, *pathOrFile = posRepo, posPath
		if posLocal != "" {
			localFlagSet := false
			fs.Visit(func(f *flag.Flag) {
				if f.Name == "LocalTarget" {
					localFlagSet = true
				}
			})
			if localFlagSet {
				return fmt.Errorf(
					"%w: the destination was given twice: -LocalTarget %q and %q",
					errUsage, *localTarget, posLocal)
			}
			if fi, statErr := os.Stat(posLocal); statErr == nil && fi.IsDir() {
				*localTarget = posLocal
			} else if *recurse {
				// A recursive pull's target is a directory that usually does
				// not exist yet - creating it is the point.
				*localTarget = posLocal
			} else {
				outFile = posLocal
			}
		}
	}
	if c.repo == "" || *pathOrFile == "" {
		return fmt.Errorf("%w: -RepositoryName and -RepositoryPathOrFile are required", errUsage)
	}

	// Reads default to anonymous when nothing was provided - see credentials().
	c.readDefaultsAnonymous = true

	client, d, err := connect(ctx, c)
	if err != nil {
		return err
	}
	say(c.stdoutQuiet(), "   server : %s", c.server)
	say(c.stdoutQuiet(), "   as     : %s", describeIdentity(client))

	// One asset, or a whole subtree.
	//
	// Recursion tries a narrowed server-side query first and only falls back to
	// paging the entire repository listing when that comes back empty - see
	// ListAssetsUnder. Even the narrowed query still walks the repository's
	// search index rather than the server's own records, which is why -Recurse
	// remains opt-in rather than the default.
	var assets []nexus.Asset
	if *recurse {
		assets, err = client.ListAssetsUnder(ctx, c.repo, *pathOrFile)
		if err != nil {
			return err
		}
		if len(assets) == 0 {
			return fmt.Errorf("nothing at or below %s in %s", *pathOrFile, c.repo)
		}
	} else {
		one, err := client.FindAsset(ctx, c.repo, *pathOrFile)
		if err != nil {
			return err
		}
		if one == nil {
			return fmt.Errorf("no asset at %s in %s\n"+
				"            if that is a folder, add -Recurse", *pathOrFile, c.repo)
		}
		assets = []nexus.Asset{*one}
	}

	// Where each asset lands. For a single file it is the target directory. For
	// a subtree the layout below the requested folder is preserved, or every
	// file would collapse into one directory and collide.
	base := nexus.NormaliseAssetPath(*pathOrFile)
	d.Field("assets to consider", len(assets))
	p := &xfer.Puller{Client: client, DryRun: c.dryRun, NoChecksum: c.noChecksum,
		Watch: c.watch(), Debug: d}

	// Decide the work first, so exclusion and destination paths are settled
	// before anything runs in parallel.
	type job struct {
		asset *nexus.Asset
		dest  string
	}
	var jobs []job
	for i := range assets {
		a := &assets[i]
		if excluded(exclude, filepath.Base(a.Path)) {
			continue
		}
		dest, err := pullDest(*localTarget, base, a.Path, *recurse)
		if err != nil {
			return fmt.Errorf("asset %s: %w", a.Path, err)
		}
		// A positional LOCAL that is not a directory names the output file
		// exactly, curl -o style. Only ever set on a single-file pull, so
		// overriding the one job's destination is the whole feature.
		if outFile != "" {
			dest = outFile
		}
		jobs = append(jobs, job{asset: a, dest: dest})
	}

	// Nothing left to fetch is NOT a successful pull.
	//
	// Push guards both empty shapes - nothing found, and nothing left after
	// -Exclude - and pull guarded only the first. So `pull -Recurse -Exclude
	// '*'` printed an empty table, "Downloaded: 0", and exited 0. Same shape
	// as the all-refused push, arrived at from the other direction.
	if len(jobs) == 0 {
		return fmt.Errorf("%w: nothing to pull - all %d asset(s) were excluded",
			errUsage, len(assets))
	}

	workers := resolveConcurrency(c.workers, c.debug1 || c.debug2, c.quiet)
	outcomes := runTransfers(len(jobs), workers,
		func(i int) string { return jobs[i].asset.Path },
		func(i int) xfer.Outcome {
			r, err := p.Pull(ctx, jobs[i].asset, jobs[i].dest)
			// The asset path comes from the server listing, and Pull does not
			// carry the remote checksum, so both are filled in here where they
			// are known.
			o := r.Outcome(err)
			o.AssetPath = jobs[i].asset.Path
			_, o.RemoteHash = jobs[i].asset.Checksum.Best()
			o.RemoteModified = jobs[i].asset.LastModified
			return o
		})

	tbl, sum, firstErr := summarise(outcomes, pullDirection, c.repo, d)

	if c.jsonOut {
		if err := emitJSON("pull", c.repo, *pathOrFile, c.dryRun, outcomes, sum); err != nil {
			return err
		}
	} else {
		if !c.quiet {
			tbl.Render(os.Stdout)
		}
		fmt.Println(sum.String())
	}
	reportToActions("Nexus pull", tbl, sum)
	return verdict(sum, firstErr)
}
