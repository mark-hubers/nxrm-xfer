package main

import (
	"strings"
	"testing"
)

// An asset whose path IS the requested prefix lands where the non-recursive
// form would put it - and does not abort the run.
//
// ListAssetsUnder deliberately includes that exact match, TrimPrefix does not
// fire on it, so rel kept its leading slash and safeJoin refused it as an
// absolute path. One such asset killed every other asset in the run.
func TestRecursePullOnAnExactPathDoesNotAbort(t *testing.T) {
	bin := buildBinary(t)
	const body = "the artifact bytes"
	srv := fakeNexus(t, "raw", map[string]string{"/area/thing.jar": body}, nil)
	defer srv.Close()

	dir := t.TempDir()
	stdout, stderr, code := run(t, bin, nil, "pull",
		"-RepoServerUrl", srv.URL, "-RepositoryName", "r",
		"-RepositoryPathOrFile", "/area/thing.jar", "-LocalTarget", dir,
		"-Anonymous", "-Recurse")

	if code != exitOK {
		t.Errorf("exit %d: %s", code, stderr)
	}
	if strings.Contains(stderr, "refusing an absolute path") {
		t.Error("the traversal guard rejected the server's own exact match")
	}
	if !strings.Contains(stdout, "Downloaded: 1") {
		t.Errorf("the file was not fetched: %q", stdout)
	}
}
