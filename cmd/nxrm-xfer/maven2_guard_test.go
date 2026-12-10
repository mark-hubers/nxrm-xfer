package main

// The maven2 guard: -RepositoryPath is refused because coordinates come
// from the directory layout, and a prefix would be folded into the groupId.
import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// maven2 must refuse -RepositoryPath.
//
// The path is prefixed onto the asset directory before coordinates are derived,
// and the resolver takes all-but-the-last-two segments as the group. So
// -RepositoryPath staging with com/example/foo/1.2.3/foo-1.2.3.jar yields
// groupId "staging.com.example".
//
// Nothing caught it: the filename proof only checks the last two segments, the
// upload succeeds, and post-upload verification passes too because the stored
// path matches the mangled coordinates. Every check agrees and the artifact is
// in the wrong place under the wrong name.
func TestMaven2RefusesARepositoryPath(t *testing.T) {
	bin := buildBinary(t)
	srv := fakeNexus(t, "maven2", map[string]string{}, nil)
	defer srv.Close()

	_, stderr, code := run(t, bin, nil, "push",
		"-RepoServerUrl", srv.URL, "-RepositoryName", "r",
		"-RepositoryPath", "staging", "-LocalSource", t.TempDir(),
		"-Anonymous", "-Dryrun")

	if code != exitUsage {
		t.Errorf("exit %d, want %d", code, exitUsage)
	}
	if !strings.Contains(stderr, "maven2 takes no -RepositoryPath") {
		t.Errorf("error does not explain the refusal: %q", stderr)
	}
	// It must say what to do instead, not just what not to do.
	if !strings.Contains(stderr, "groupId") {
		t.Errorf("error does not say why it matters: %q", stderr)
	}
}

// A raw repository still accepts one, or the guard is too wide.
//
// This pushes a REAL FILE. It used to push an empty directory, so there was
// nothing for a guard to reject and it passed whether the guard was correct,
// too wide, or rejecting every format on earth. It is the control for the
// maven2 refusal, and a control that cannot fail reads as coverage while
// providing none.
func TestRawStillAcceptsARepositoryPath(t *testing.T) {
	bin := buildBinary(t)
	srv := fakeNexus(t, "raw", map[string]string{}, nil)
	defer srv.Close()

	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "thing.jar"),
		[]byte("the artifact bytes"), 0o644); err != nil {
		t.Fatal(err)
	}

	stdout, stderr, code := run(t, bin, nil, "push",
		"-RepoServerUrl", srv.URL, "-RepositoryName", "r",
		"-RepositoryPath", "staging", "-LocalSource", src,
		"-Anonymous", "-Dryrun")
	if code != exitOK {
		t.Errorf("raw with -RepositoryPath exited %d: %s", code, stderr)
	}
	// And the file was actually considered, rather than the run finding
	// nothing to do and calling that success.
	if !strings.Contains(stdout, "thing.jar") {
		t.Errorf("the file never appeared in the output:\n%s", stdout)
	}
	if strings.Contains(stderr, "takes no -RepositoryPath") {
		t.Error("the maven2 refusal fired on a raw repository")
	}
}
