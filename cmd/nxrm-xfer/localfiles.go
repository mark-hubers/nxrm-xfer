package main

// The rules about LOCAL paths and local files.
//
// Separated from the command wiring because this is the part with the sharp
// edges. A path that escapes the target, a pattern that matches nothing, a
// destination that collides - these are where the bugs have actually been, and
// they were spread between flag parsing and the middle of two command bodies.
//
// Nothing here talks to Nexus.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// pullDest decides where one asset lands on disk.
//
// Two shapes, and the difference matters. Without -Recurse every asset goes
// into the target directory by its own name. With it, the layout below the
// requested folder is preserved, or a tree of a hundred files would collapse
// into one directory and collide.
//
// base is the requested path, already normalised. assetPath comes from the
// SERVER listing, so it is data, not something to be trusted: the recursive
// branch runs it through safeJoin.
//
// It used to live inline in runPull's job loop, where it could not be tested
// without running a whole pull.
func pullDest(localTarget, base, assetPath string, recurse bool) (string, error) {
	// filepath.Base is safe by construction: it cannot contain a separator, so
	// it cannot escape the target.
	flat := filepath.Join(localTarget, filepath.Base(assetPath))
	if !recurse {
		return flat, nil
	}

	rel := strings.TrimPrefix(assetPath, strings.TrimRight(base, "/")+"/")

	// An asset whose path IS the prefix is the file itself, not something
	// underneath it.
	//
	// ListAssetsUnder deliberately includes that exact match, and TrimPrefix
	// does not fire on it - so rel kept its leading slash, safeJoin refused it
	// as an absolute path, and ONE such asset aborted the whole run. Anyone
	// pulling a file path with -Recurse hit it. On Windows IsAbs("/x") is
	// false, so instead of failing it silently mirrored the entire server path
	// under the target: the same input, two different wrong answers.
	//
	// The right destination is the one the non-recursive form already worked
	// out.
	if rel == assetPath {
		return flat, nil
	}

	// The server chose this path. Checked, not trusted.
	return safeJoin(localTarget, rel)
}

// excluded reports whether a filename matches any pattern.
func excluded(patterns []string, name string) bool {
	for _, pat := range patterns {
		// The error is ignored HERE because the patterns were validated up
		// front by checkPatterns. Validating at match time would report the
		// same bad pattern once per file.
		if ok, err := filepath.Match(pat, name); err == nil && ok {
			return true
		}
	}
	return false
}

// collect lists the files a push sends from root.
//
// A symlink inside the folder that resolves outside it stops the run. A
// cloned tree can carry dist/notes.txt -> ~/.ssh/id_rsa, and the upload
// follows links, so the key would be pushed by someone who only named dist.
// root itself is not checked: the person running the tool named it.
func collect(root string, recurse bool) ([]string, error) {
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		realRoot = root // Walk reports a missing root below
	}
	var out, leaving []string
	err = filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			if !recurse && p != root {
				return filepath.SkipDir
			}
			return nil
		}
		if p != root && info.Mode()&os.ModeSymlink != 0 {
			if real, err := filepath.EvalSymlinks(p); err == nil && !within(realRoot, real) {
				leaving = append(leaving, p+" -> "+real)
				return nil
			}
		}
		out = append(out, p)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(leaving) > 0 {
		return nil, fmt.Errorf("%w: %s holds links that lead outside it, and pushing would\n"+
			"            upload what they point at:\n               %s\n"+
			"            Copy the files in, or push them by name with -LocalSource FILE",
			errUsage, root, strings.Join(leaving, "\n               "))
	}
	return out, nil
}

// within reports whether path is base or below it. Both must already have
// their symlinks resolved.
func within(base, path string) bool {
	rel, err := filepath.Rel(base, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// checkPatterns rejects a malformed -Exclude before any work is done.
//
// excluded() discards filepath.ErrBadPattern, so `-Exclude '[abc'` matched
// nothing, reported nothing, and the file it was meant to hold back was
// uploaded. The exclusion list is how somebody keeps a key or a .env out of an
// artifact push, so a silently inert pattern has teeth.
//
// Checked once up front rather than per file, which would report the same bad
// pattern hundreds of times.
func checkPatterns(patterns []string) error {
	for _, pat := range patterns {
		if _, err := filepath.Match(pat, "probe"); err != nil {
			return fmt.Errorf("%w: -Exclude %q is not a valid pattern: %v",
				errUsage, pat, err)
		}
	}
	return nil
}

// safeJoin builds a destination inside root, refusing anything that escapes it.
//
// # WHY A SERVER-SUPPLIED PATH CANNOT BE TRUSTED
//
// The destination for a recursive pull is derived from the asset path in the
// Nexus listing. That is data from the server, and filepath.Join CLEANS ".."
// segments rather than rejecting them - so an asset path containing ../ walks
// out of -LocalTarget and writes wherever it likes.
//
// On Windows the exposure is wider, because filepath.Join also treats a
// backslash as a separator and FromSlash leaves any backslashes in the asset
// path untouched. The Windows binary has never been executed, which is a reason
// to be stricter here rather than more relaxed.
func safeJoin(root, rel string) (string, error) {
	if rel == "" {
		return "", fmt.Errorf("empty destination path")
	}
	// Reject before cleaning, so an absolute path is refused rather than
	// quietly reinterpreted.
	//
	// Not filepath.IsAbs alone: that answers by the rules of whatever platform
	// this binary happens to run on, and on Windows IsAbs("/etc/passwd") is
	// FALSE - so the guard never fired there and the path was quietly
	// reinterpreted, the exact thing promised above. The input is server data
	// in URL form, so it is judged by every platform's idea of absolute at
	// once: a leading slash or backslash, a drive letter, or whatever the
	// local IsAbs adds. One input, one answer, on every platform.
	if strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, `\`) ||
		filepath.IsAbs(rel) ||
		(len(rel) >= 2 && rel[1] == ':' &&
			('a' <= rel[0] && rel[0] <= 'z' || 'A' <= rel[0] && rel[0] <= 'Z')) {
		return "", fmt.Errorf("refusing an absolute path from the server: %q", rel)
	}

	cleanRoot, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	joined := filepath.Join(cleanRoot, filepath.FromSlash(rel))

	// The check is on the RESULT, not the input. Anything else is a blocklist,
	// and a blocklist of path tricks is a losing game.
	inside, err := filepath.Rel(cleanRoot, joined)
	if err != nil {
		return "", err
	}
	if inside == ".." || strings.HasPrefix(inside, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf(
			"refusing to write outside %s: the server offered a path that escapes it (%q)",
			root, rel)
	}
	// A file can never BE the target directory. Without this, an asset path
	// like "area/." would be written as the target itself, or beside it as
	// target.part.
	if inside == "." {
		return "", fmt.Errorf(
			"refusing to write %s itself: the server offered a path that names the directory (%q)",
			root, rel)
	}

	// AND THE SAME CHECK AGAIN ON THE RESOLVED PATH, BECAUSE THE ONE ABOVE IS
	// ONLY LEXICAL.
	//
	// filepath.Rel compares strings. It cannot see a SYMLINK that was already
	// in the target directory before the pull started. Measured 2026-08-29:
	// with an "escape" symlink inside -LocalTarget pointing elsewhere, a
	// server path of /area/escape/pwned.txt passed every check above and
	// resolved outside the target.
	//
	// It needs two things at once - a pre-existing symlink in the target AND a
	// server path that walks through its name - so it is narrower than plain
	// ../ traversal, which was already blocked. It is still exactly the case
	// the design comment claims to cover: the server chose this path, and the
	// server is not trusted.
	//
	// Resolved with EvalSymlinks on the deepest part that EXISTS. The full
	// path usually does not exist yet - that is the point of a download - so
	// resolving it directly always fails and would refuse every legitimate
	// pull. Walking up to the nearest existing ancestor is what makes this
	// checkable at all.
	if err := checkResolvedInside(cleanRoot, joined); err != nil {
		return "", err
	}
	return joined, nil
}

// checkResolvedInside re-runs the containment check with symlinks resolved.
//
// Only the existing part of the path can be resolved, so it climbs to the
// nearest ancestor that exists and checks that. A symlink cannot be traversed
// unless it exists, so an ancestor that is absent cannot be an escape route.
func checkResolvedInside(cleanRoot, joined string) error {
	realRoot, err := filepath.EvalSymlinks(cleanRoot)
	if err != nil {
		// The target itself does not exist yet, which is normal: it is created
		// on the way. Nothing has been resolved, so nothing can have escaped.
		return nil //nolint:nilerr // absence is not an escape
	}

	probe := filepath.Dir(joined)
	for {
		resolved, err := filepath.EvalSymlinks(probe)
		if err == nil {
			inside, relErr := filepath.Rel(realRoot, resolved)
			if relErr != nil {
				return relErr
			}
			if inside == ".." || strings.HasPrefix(inside, ".."+string(filepath.Separator)) {
				return fmt.Errorf(
					"refusing to write outside %s: %q resolves to %s, outside the target - "+
						"a symlink in the destination leads out of it",
					cleanRoot, probe, resolved)
			}
			return nil
		}
		parent := filepath.Dir(probe)
		// Bounded against cleanRoot, the UNRESOLVED root, because probe is
		// unresolved too. Comparing it against realRoot instead ended the
		// climb immediately on macOS, where a temp dir under /var resolves to
		// /private/var and the resolved root is LONGER than the path being
		// climbed - so escape/deeper/pwned.txt was accepted while
		// escape/pwned.txt was caught. Found by this fix's own test.
		if parent == probe || len(parent) < len(cleanRoot) {
			// Climbed past the root without finding anything that exists, so
			// there is no symlink in the way to have been traversed.
			return nil
		}
		probe = parent
	}
}

// absOrAsGiven expands a path so the output says where a file really is.
//
// A relative path like ./out/x.jar is only meaningful if you know the working
// directory, and a log read later, or by someone else, does not. If the
// absolute form cannot be worked out, the original is returned rather than
// nothing - a path that is merely relative beats no path at all.
func absOrAsGiven(path string) string {
	if path == "" {
		return ""
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return path
	}
	return abs
}
