package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/mark-hubers/nxrm-xfer/internal/xfer"
)

// pushShortForm reads push LOCAL REPO/PATH: from, then to.
//
// LOCAL must exist on this machine. That is what catches the two words typed
// the other way round, before anything is sent to a server that takes writes.
func pushShortForm(pos []string) (local, repo, repoPath string, err error) {
	if len(pos) != 2 {
		return "", "", "", fmt.Errorf(
			"%w: unexpected argument %q.\n"+
				"            The short form takes two: push LOCAL REPO/PATH", errUsage, pos[0])
	}
	local = pos[0]
	if _, statErr := os.Stat(local); statErr != nil {
		return "", "", "", fmt.Errorf(
			"%w: %q is not a file or folder on this machine.\n"+
				"            The order is: push LOCAL REPO/PATH", errUsage, local)
	}
	dest := strings.ReplaceAll(pos[1], "\\", "/")
	// The other half of the same check. When the second word is on this
	// machine too, nothing here can tell which one is the destination.
	// Only "not there" clears it: a path that cannot be looked at may be there.
	if _, statErr := os.Stat(dest); !errors.Is(statErr, os.ErrNotExist) {
		return "", "", "", fmt.Errorf(
			"%w: %q and %q are both on this machine, so the short form cannot tell\n"+
				"            which is the destination. Say it in full:\n"+
				"            push -LocalSource LOCAL -RepositoryName REPO -RepositoryPath PATH",
			errUsage, local, pos[1])
	}
	repo, repoPath, _ = strings.Cut(dest, "/")
	if repo == "" || strings.HasPrefix(repo, ".") {
		return "", "", "", fmt.Errorf(
			"%w: %q does not start with a repository name: REPO/PATH",
			errUsage, pos[1])
	}
	return local, repo, strings.Trim(repoPath, "/"), nil
}

func runPush(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("push", flag.ExitOnError)
	commandUsage(fs, `push - upload a file or a folder to Nexus

   nxrm-xfer push LOCAL REPO/PATH [-Recurse] [-Dryrun] [-UserName ACCOUNT]
   nxrm-xfer push LOCAL REPO           the top of the repository, no folder
   nxrm-xfer push -LocalSource LOCAL -RepositoryName REPO [-RepositoryPath PATH]

      LOCAL   the folder or file on this machine to send
      REPO    the repository on the server
      PATH    the folder inside that repository to put things in.
              Leave it off and they go at the top of the repository.

   REPO/PATH is one word. Up to the first slash is the repository.

   A folder sends what is in it. The folder's own name is not added.
   One file goes into PATH under its own name.
   -Dryrun lists what would go and moves no files.

   What to send comes first, then where. Pull is the other way round.
   The first word must be on this machine and the second must not be.
   Anything else is refused and nothing is uploaded. That catches most
   swapped words, not all. When unsure, use the three flags.

   Flag names ignore case and take one dash or two: --repository-name
   works. Repository names and paths must be typed exactly.
   A backslash in the destination is read as a slash.

   Put your repository name where REPO is. A push needs an account:
   -UserName, or NXRM_XFER_USER.

      nxrm-xfer push testdir REPO/team/test -Recurse -Dryrun -UserName ACCOUNT
      nxrm-xfer push testdir/one.txt REPO/team/test -UserName ACCOUNT

   More, ready to paste: nxrm-xfer -Examples`)
	var c commonFlags
	addCommon(fs, &c)
	repoPath := fs.String("RepositoryPath", "", "folder inside the repository to upload into, may be empty")
	localSource := fs.String("LocalSource", "", "local directory, or one file, to upload")
	tag := fs.String("UploaderTag", "", "tag recorded against the upload")
	recurse := fs.Bool("Recurse", false, "include subdirectories")
	var exclude excludeList
	fs.Var(&exclude, "Exclude", "filename pattern to leave out, repeatable")
	pos, err := parseCommandWithPositionals(fs, args, &c, 2)
	if err != nil {
		return err
	}
	if err := checkPatterns(exclude); err != nil {
		return err
	}
	if len(pos) > 0 {
		local, repo, path, err := pushShortForm(pos)
		if err != nil {
			return err
		}
		// A flag that says something else is refused, not outvoted. Typed
		// counts, not non-empty: -RepositoryPath= means the top of the
		// repository, and that is something else too.
		typed, _ := scanArgs(fs, args)
		switch {
		case typed["localsource"] && *localSource != local:
			return fmt.Errorf("%w: the source was given twice and differently: -LocalSource %q and %q",
				errUsage, *localSource, local)
		case (typed["repositoryname"] || c.repo != "") && c.repo != repo:
			return fmt.Errorf("%w: the repository was given twice and differently: -RepositoryName %q and %q",
				errUsage, c.repo, repo)
		case (typed["repositorypath"] || *repoPath != "") && *repoPath != path:
			return fmt.Errorf("%w: the path was given twice and differently: -RepositoryPath %q and %q",
				errUsage, *repoPath, path)
		}
		*localSource, c.repo, *repoPath = local, repo, path
	}
	if c.repo == "" || *localSource == "" {
		return fmt.Errorf("%w: push needs a source and a repository.\n"+
			"            push LOCAL REPO/PATH   or   -LocalSource LOCAL -RepositoryName REPO", errUsage)
	}

	client, d, err := connect(ctx, c)
	if err != nil {
		return err
	}

	// Ask the server what the repository IS. The upload API takes different
	// field names per format, so guessing wrong does not fail cleanly - it can
	// store the file somewhere nobody expects.
	repoInfo, err := client.GetRepository(ctx, c.repo)
	if err != nil {
		return err
	}
	say(c.stdoutQuiet(), "   server : %s", c.server)
	say(c.stdoutQuiet(), "   as     : %s", describeIdentity(client))
	say(c.stdoutQuiet(), "   repo   : %s  format=%s type=%s", c.repo, repoInfo.Format, repoInfo.Type)

	// maven2 derives its coordinates from the directory layout, so a
	// -RepositoryPath prefix becomes part of the groupId.
	//
	// -RepositoryPath staging with com/example/foo/1.2.3/foo-1.2.3.jar
	// yields groupId "staging.com.example". Nothing catches it: the
	// filename proof only checks the last two segments, the upload
	// succeeds, and post-upload verification passes because the stored
	// path matches the mangled coordinates. Every check agrees and the
	// artifact is in the wrong place under the wrong name.
	//
	// Refused rather than silently ignored, because a caller who typed it
	// meant something by it.
	if repoInfo.Format == "maven2" && *repoPath != "" {
		return fmt.Errorf(
			"%w: maven2 takes no -RepositoryPath.\n"+
				"            Coordinates come from the directory layout under -LocalSource,\n"+
				"            so a prefix would be folded into the groupId. Drop -RepositoryPath\n"+
				"            and lay the tree out as com/example/artifact/version/file.jar",
			errUsage)
	}

	files, err := collect(*localSource, *recurse)
	if err != nil {
		return err
	}

	// -LocalSource may name ONE FILE, not just a directory. collect already
	// yields it, but the push root must then be the file's PARENT: the
	// relative math in AssetPathFor needs a directory to be relative TO, and
	// with the file itself as root it computed ".." and refused its own input
	// as "outside" itself. -AiHelp and HOWTO promised "a file or tree" the
	// whole time; measured 2026-09-02 (an outside review that RAN it), the
	// file half had never worked. The file lands at -RepositoryPath/<name>.
	pushRoot := *localSource
	if fi, statErr := os.Stat(pushRoot); statErr == nil && !fi.IsDir() {
		pushRoot = filepath.Dir(pushRoot)
	}

	d.Field("format", repoInfo.Format)
	d.Field("files found", len(files))
	p := &xfer.Pusher{
		Client: client, Repository: c.repo, RepoPath: *repoPath,
		UploaderTag: *tag, DryRun: c.dryRun, Format: repoInfo.Format,
		Watch:      c.watch(),
		NoChecksum: c.noChecksum, Debug: d,
	}

	// Nothing to send is NOT a successful publish.
	//
	// Without this, pointing -LocalSource at the wrong directory - or at one
	// that has not been built yet - printed "Uploaded: 0 (0 B)" and exited 0,
	// and the CI step that was supposed to ship an artifact went green having
	// shipped nothing.
	//
	// This is a different thing from "skipping everything is success".
	// Skipping means the files were found, compared, and already there. Zero
	// files means the tool was pointed somewhere with nothing in it. Pull has
	// refused the same shape all along.
	if len(files) == 0 {
		return fmt.Errorf("%w: nothing to push - no files under %s",
			errUsage, *localSource)
	}

	var todo []string
	for _, f := range files {
		if excluded(exclude, filepath.Base(f)) {
			continue
		}
		todo = append(todo, f)
	}

	// Same outcome, different cause, so it gets its own sentence: the patterns
	// matched everything and there is nothing left to send.
	if len(todo) == 0 {
		return fmt.Errorf("%w: nothing to push - all %d file(s) under %s were excluded",
			errUsage, len(files), *localSource)
	}

	workers := resolveConcurrency(c.workers, c.debug1 || c.debug2, c.quiet)
	outcomes := runTransfers(len(todo), workers,
		func(i int) string { return todo[i] },
		func(i int) xfer.Outcome {
			r, err := p.Push(ctx, pushRoot, todo[i])
			o := r.Outcome(err)
			if o.LocalPath == "" {
				// A push that failed before it read the file has no path of its
				// own. Without this the failure is reported against "".
				o.LocalPath = todo[i]
			}
			return o
		})

	// A failing file does not abandon the rest.
	//
	// This used to return on the first error. That was not possible once
	// uploads ran in parallel, and the old behaviour was the worse one anyway:
	// a single bad artifact in a tree of fifty hid the state of the other
	// forty-nine, so each run revealed one problem at a time.
	tbl, sum, firstErr := summarise(outcomes, pushDirection, c.repo, d)

	if c.jsonOut {
		if err := emitJSON("push", c.repo, *repoPath, c.dryRun, outcomes, sum); err != nil {
			return err
		}
	} else {
		if !c.quiet {
			tbl.Render(os.Stdout)
		}
		fmt.Println(sum.String())
	}
	reportToActions("Nexus push", tbl, sum)
	return verdict(sum, firstErr)
}
