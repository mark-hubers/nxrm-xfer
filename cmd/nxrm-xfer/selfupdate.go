package main

// UPDATING FROM NEXUS, BY THE SAME MECHANISM EVERY OTHER TRANSFER USES.
//
// The release publishes the binaries into a raw repository under
// <prefix>/<version>/, with SHA256SUMS beside them. That is enough to answer
// both questions this file exists for: what versions are there, and are the
// bytes I just downloaded the bytes that were published.
//
// # NEVER AUTOMATIC. IT IS ASKED FOR, EVERY TIME
//
// A tool that silently changes version between two runs of the same pipeline
// is a reproducibility problem, not a convenience. This repo's whole design
// values knowing exactly what ran - the checksum skip exists so Nexus
// timestamps keep meaning something. An updater that fires on its own would
// undo that thinking one flag at a time.
//
// So: -CheckUpdate reports and changes nothing. -SelfUpdate replaces the
// binary, and only when a person asked it to.
//
// # WHAT THE CHECKSUM DOES AND DOES NOT PROVE
//
// SHA256SUMS lives in the same repository as the binary. It proves the
// download arrived intact - a truncated body, a proxy that rewrote the
// payload, a half-written file. It proves NOTHING about whether the published
// artifact is genuine, because anyone who can write the binary can write the
// checksum file next to it.
//
// Real supply-chain protection needs a signature whose key does not live where
// the artifact lives - cosign, minisign, GPG. That is a bigger decision than
// an update flag, and this flag must not pretend to be it. Said here, and said
// in -AiHelp, rather than left for somebody to assume.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/mark-hubers/nxrm-xfer/internal/nexus"
)

// updateSource is where releases live. Overridable so a test, or a team with
// its own mirror, does not have to patch the binary.
type updateSource struct {
	Repository string
	Prefix     string
}

func defaultUpdateSource() updateSource {
	// The prod group, not the repository a release is published to. A
	// release lands in dev and is then MOVED to prod, so dev holds only
	// releases nobody has promoted yet - and nothing once they have.
	src := updateSource{Repository: defaultUpdateRepo}
	// The built-in prefix goes through the same normaliser as the one from
	// the environment. It did not, and a build given "tools/x" printed its
	// source as "raw-hostedtools/x". An unset prefix stays unset.
	if defaultUpdatePrefix != "" {
		src.Prefix = nexus.NormaliseAssetPath(defaultUpdatePrefix)
	}
	if r := os.Getenv("NXRM_XFER_UPDATE_REPO"); r != "" {
		src.Repository = r
	}
	if p := os.Getenv("NXRM_XFER_UPDATE_PREFIX"); p != "" {
		src.Prefix = nexus.NormaliseAssetPath(p)
	}
	return src
}

// assetNameForThisPlatform is the file this build would replace itself with.
func assetNameForThisPlatform() string {
	name := fmt.Sprintf("nxrm-xfer-%s-%s", runtime.GOOS, runtime.GOARCH)
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return name
}

// findNewest lists the version folders and returns the highest, or "" when the
// repository holds none.
//
// Every version is listed and compared rather than trusting a "latest" pointer,
// because there is not one here: a raw repository is a directory of files, and
// inventing a floating marker would be one more thing that can be stale.
func findNewest(ctx context.Context, c *nexus.Client, src updateSource) (string, error) {
	assets, err := c.ListAssetsUnder(ctx, src.Repository, src.Prefix)
	if err != nil {
		return "", err
	}
	best := ""
	for _, a := range assets {
		// <prefix>/<version>/SHA256SUMS is the marker of a complete release.
		// Keying on the binary name instead would find a half-uploaded one.
		if path.Base(a.Path) != "SHA256SUMS" {
			continue
		}
		v := path.Base(path.Dir(a.Path))
		if !strings.HasPrefix(v, "v") {
			continue
		}
		if best == "" || compareVersions(v, best) > 0 {
			best = v
		}
	}
	return best, nil
}

// compareVersions orders two v-prefixed versions. Positive when a is newer.
//
// STRING COMPARISON IS WRONG AND THE FAILURE IS SILENT: "v1.0.10" sorts BELOW
// "v1.0.9", so the tenth patch release would never be offered. Compared
// numerically, segment by segment.
//
// A prerelease (v1.0.1-rc1) sorts BELOW its release (v1.0.1), which is what
// semver says and what stops an rc being offered as an upgrade over the real
// thing.
func compareVersions(a, b string) int {
	aNum, aPre := splitVersion(a)
	bNum, bPre := splitVersion(b)

	for i := 0; i < len(aNum) || i < len(bNum); i++ {
		var x, y int
		if i < len(aNum) {
			x = aNum[i]
		}
		if i < len(bNum) {
			y = bNum[i]
		}
		if x != y {
			if x > y {
				return 1
			}
			return -1
		}
	}
	switch {
	case aPre == bPre:
		return 0
	case aPre == "": // a is a release, b is a prerelease of it
		return 1
	case bPre == "":
		return -1
	case aPre > bPre:
		return 1
	default:
		return -1
	}
}

// splitVersion turns "v1.2.3-rc1" into ([1 2 3], "rc1").
func splitVersion(v string) ([]int, string) {
	v = strings.TrimPrefix(v, "v")
	core, pre, _ := strings.Cut(v, "-")
	var nums []int
	for _, part := range strings.Split(core, ".") {
		n, err := strconv.Atoi(part)
		if err != nil {
			// A segment that is not a number stops the comparison rather than
			// being guessed at. Two versions this tool cannot order are better
			// than two it orders wrongly.
			break
		}
		nums = append(nums, n)
	}
	return nums, pre
}

// checksumFor reads SHA256SUMS and returns the digest recorded for name.
func checksumFor(sums, name string) (string, error) {
	for _, line := range strings.Split(sums, "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		// The conventional format is "<digest>  <name>", and the name may carry
		// a leading * for binary mode.
		if strings.TrimPrefix(fields[1], "*") == name {
			return strings.ToLower(fields[0]), nil
		}
	}
	return "", fmt.Errorf("SHA256SUMS has no line for %s", name)
}

// runCheckUpdate reports what is available and changes nothing.
func runCheckUpdate(ctx context.Context, c *nexus.Client, src updateSource) (newest string, newer bool, err error) {
	newest, err = findNewest(ctx, c, src)
	if err != nil {
		return "", false, err
	}
	if newest == "" {
		return "", false, fmt.Errorf(
			"no releases found in %s under %s.\n"+
				"            Check -RepositoryName and the path, or set\n"+
				"            NXRM_XFER_UPDATE_REPO / NXRM_XFER_UPDATE_PREFIX",
			src.Repository, src.Prefix)
	}
	// A dev build has no version to compare, so anything published is newer.
	if version == "dev" {
		return newest, true, nil
	}
	return newest, compareVersions(newest, version) > 0, nil
}

// replaceSelf writes newBytes over the running executable.
//
// # WINDOWS CANNOT OVERWRITE A RUNNING EXECUTABLE. IT CAN RENAME ONE
//
// So the running file is moved aside first and the new bytes are written at the
// original path. The displaced file cannot be deleted while it is running -
// Windows holds it - so it is left as <name>.old and removed on the NEXT run.
// That is why cleanOldBinary exists and is called at startup.
//
// Unix has no such restriction: a rename over a running binary is fine because
// the kernel keeps the open inode. The same code path is used anyway, so there
// is one behaviour to reason about and one to test, and the .old file is
// removed immediately where that is allowed.
//
// NOTHING IS TRUNCATED. The new bytes go to a temp file in the same directory
// first - same directory so the final step is a rename within one filesystem,
// which is atomic. A failure at any point leaves the original binary intact and
// working, which matters more than the update succeeding.
func replaceSelf(exe string, newBytes []byte, mode os.FileMode) error {
	dir := filepath.Dir(exe)

	tmp, err := os.CreateTemp(dir, ".nxrm-xfer-new-*")
	if err != nil {
		return fmt.Errorf("could not create a temp file beside %s: %w", exe, err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }() // best-effort; a no-op once the rename has moved it

	if _, err := tmp.Write(newBytes); err != nil {
		_ = tmp.Close() // the write error is the story; a close error adds nothing
		return fmt.Errorf("writing the new binary: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("closing the new binary: %w", err)
	}
	if err := os.Chmod(tmpName, mode); err != nil {
		return fmt.Errorf("setting permissions on the new binary: %w", err)
	}

	old := exe + ".old"
	_ = os.Remove(old) // a leftover from a previous update on Windows

	if err := os.Rename(exe, old); err != nil {
		return fmt.Errorf(
			"could not move the current binary aside: %w\n"+
				"            Nothing was changed. Check write permission on %s", err, dir)
	}
	if err := os.Rename(tmpName, exe); err != nil {
		// Put it back, and say so only if that worked: a user left with no
		// binary must be told where the old one is.
		if rerr := os.Rename(old, exe); rerr != nil {
			return fmt.Errorf("could not put the new binary in place: %w\n"+
				"            and could not restore the old one: %v\n"+
				"            The old binary is at %s. Rename it back to %s", err, rerr, old, exe)
		}
		return fmt.Errorf("could not put the new binary in place: %w (the old one is restored)", err)
	}

	// Unix lets this go now. Windows does not while the process runs, so the
	// failure is ignored and cleanOldBinary sweeps it next time.
	_ = os.Remove(old)
	return nil
}

// cleanOldBinary removes the displaced file a Windows update had to leave.
//
// Called at startup, silent, and never an error: a leftover .old is untidy, not
// broken, and refusing to run because of it would be far worse.
func cleanOldBinary() {
	exe, err := os.Executable()
	if err != nil {
		return
	}
	_ = os.Remove(exe + ".old")
}

// downloadAndVerify fetches one asset and checks it against SHA256SUMS.
func downloadAndVerify(ctx context.Context, c *nexus.Client, src updateSource, ver, assetName string) ([]byte, error) {
	base := src.Prefix + "/" + ver

	sumsAsset, err := c.FindAsset(ctx, src.Repository, base+"/SHA256SUMS")
	if err != nil {
		return nil, err
	}
	if sumsAsset == nil {
		return nil, fmt.Errorf("release %s has no SHA256SUMS", ver)
	}
	sumsBytes, err := c.FetchAsset(ctx, sumsAsset)
	if err != nil {
		return nil, fmt.Errorf("downloading SHA256SUMS: %w", err)
	}
	want, err := checksumFor(string(sumsBytes), assetName)
	if err != nil {
		return nil, err
	}

	binAsset, err := c.FindAsset(ctx, src.Repository, base+"/"+assetName)
	if err != nil {
		return nil, err
	}
	if binAsset == nil {
		return nil, fmt.Errorf("release %s has no %s (this platform is not published)", ver, assetName)
	}
	binBytes, err := c.FetchAsset(ctx, binAsset)
	if err != nil {
		return nil, fmt.Errorf("downloading %s: %w", assetName, err)
	}

	sum := sha256.Sum256(binBytes)
	got := hex.EncodeToString(sum[:])
	if got != want {
		// REFUSED, NOT INSTALLED. This is the whole reason the download happens
		// into memory rather than over the binary.
		return nil, fmt.Errorf(
			"checksum mismatch for %s in %s\n"+
				"            want %s\n"+
				"            got  %s\n"+
				"            Nothing was replaced", assetName, ver, want, got)
	}
	return binBytes, nil
}

// selfUpdate is the whole flow: find, compare, download, verify, replace.
func selfUpdate(ctx context.Context, c *nexus.Client, src updateSource, out io.Writer) error {
	newest, newer, err := runCheckUpdate(ctx, c, src)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "   running : %s\n", version)
	fmt.Fprintf(out, "   newest  : %s\n", newest)
	if !newer {
		fmt.Fprintln(out, "   -PASS-  already up to date. Nothing was changed.")
		return nil
	}

	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("could not find this binary's own path: %w", err)
	}
	// Resolved, so an update through a symlink replaces the real file rather
	// than turning the link into a copy.
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}

	info, err := os.Stat(exe)
	if err != nil {
		return fmt.Errorf("could not stat %s: %w", exe, err)
	}

	assetName := assetNameForThisPlatform()
	fmt.Fprintf(out, "   getting : %s/%s/%s\n", src.Prefix, newest, assetName)

	newBytes, err := downloadAndVerify(ctx, c, src, newest, assetName)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "   verified: sha256 matches SHA256SUMS (%d bytes)\n", len(newBytes))

	if err := replaceSelf(exe, newBytes, info.Mode().Perm()); err != nil {
		return err
	}
	fmt.Fprintf(out, "   -PASS-  %s is now %s\n", exe, newest)
	return nil
}

// runUpdate is the command layer for -CheckUpdate and -SelfUpdate.
//
// It takes the SAME connection flags as every other command - server,
// credential, proxy, retries - because updating is just another transfer and
// inventing a second way to reach Nexus would be a second thing to get wrong.
func runUpdate(ctx context.Context, invokedAs string, args []string) error {
	check := strings.Contains(strings.ToLower(invokedAs), "check")

	name := "selfupdate"
	if check {
		name = "checkupdate"
	}
	fs := flag.NewFlagSet(name, flag.ExitOnError)
	var c commonFlags
	addCommon(fs, &c)
	// -RepositoryName comes from addCommon; redefining it panics at startup.
	// Only the path needs its own flag here.
	prefix := fs.String("RepositoryPath", "",
		"path under the repository (default "+defaultUpdateSource().Prefix+")")
	if err := parseCommand(fs, args, &c); err != nil {
		return err
	}
	// The update path only READS - a version listing, SHA256SUMS, a binary -
	// so it gets the same curl-like default as pull, find and whoami: no
	// credential given means anonymous, said out loud on stderr. Found live:
	// v1.0.7's -CheckUpdate exited 3 with no credential, which is exactly
	// wrong for the credential-less cron this command exists for.
	c.readDefaultsAnonymous = true

	src := defaultUpdateSource()
	if c.repo != "" {
		src.Repository = c.repo
	}
	if *prefix != "" {
		src.Prefix = nexus.NormaliseAssetPath(*prefix)
	}
	// A build with no built-in source and nothing naming one has nowhere to
	// look. Say so before any request goes out: an empty repository name
	// would otherwise reach the server and come back as a confusing 404.
	if src.Repository == "" {
		return fmt.Errorf("%w: this build has no built-in update source. "+
			"Name one with -RepositoryName and -RepositoryPath, or set "+
			"NXRM_XFER_UPDATE_REPO and NXRM_XFER_UPDATE_PREFIX", errUsage)
	}

	client, _, err := connect(ctx, c)
	if err != nil {
		return err
	}

	say(c.quiet, "   server : %s", c.server)
	say(c.quiet, "   source : %s%s", src.Repository, src.Prefix)

	// -Dryrun becomes the read-only check, which is exactly "report what
	// would happen": the running version, the newest available, and whether
	// an update would be installed. Without this the flag was accepted and
	// ignored on the one command that overwrites an executable.
	if check || c.dryRun {
		if c.dryRun && !check {
			say(c.quiet, "   -Dryrun: checking only, this binary will not be replaced")
		}
		newest, newer, err := runCheckUpdate(ctx, client, src)
		if err != nil {
			return err
		}
		fmt.Printf("   running : %s\n", version)
		fmt.Printf("   newest  : %s\n", newest)
		if newer {
			// The hint names THIS file, whatever it was renamed to - a
			// command naming a binary that is not on the machine cannot
			// be pasted.
			fmt.Printf("   -INFO-  a newer version is available. Install it with: %s -SelfUpdate\n", invokedName())
		} else {
			fmt.Println("   -PASS-  already up to date")
		}
		// Deliberately exit 0 either way. "There is an update" is not a
		// failure, and a nonzero code here would break every pipeline that
		// runs this as a courtesy check.
		return nil
	}

	return selfUpdate(ctx, client, src, os.Stdout)
}
