package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// The recursive-pull destination, tested on its own.
//
// This logic caused a bug that aborted an entire run, and until it was lifted
// out of runPull's job loop the only way to exercise it was to run a whole
// pull against a fake server. It is the subtlest code in the command, and it
// had no test of its own.
func TestPullDest(t *testing.T) {
	// A real absolute directory, not a hardcoded "/tmp/out". safeJoin runs the
	// target through filepath.Abs, and on Windows that pinned a drive letter
	// onto the hardcoded form ("D:\tmp\out") that the expectations lacked.
	// TempDir is absolute on every platform, so want and got agree everywhere.
	target := t.TempDir()

	for _, c := range []struct {
		name      string
		base      string
		assetPath string
		recurse   bool
		want      string
	}{
		{
			name:      "without -Recurse everything lands by its own name",
			base:      "/area",
			assetPath: "/area/deep/nested/thing.jar",
			recurse:   false,
			want:      filepath.Join(target, "thing.jar"),
		},
		{
			name:      "with -Recurse the layout below the folder is kept",
			base:      "/area",
			assetPath: "/area/deep/nested/thing.jar",
			recurse:   true,
			want:      filepath.Join(target, "deep", "nested", "thing.jar"),
		},
		{
			// The bug. ListAssetsUnder includes the exact match, TrimPrefix
			// does not fire on it, rel kept its leading slash and safeJoin
			// refused it - so one such asset killed every other asset in the
			// run.
			name:      "an asset that IS the requested path is the file itself",
			base:      "/area/thing.jar",
			assetPath: "/area/thing.jar",
			recurse:   true,
			want:      filepath.Join(target, "thing.jar"),
		},
		{
			name:      "a trailing slash on the base changes nothing",
			base:      "/area/",
			assetPath: "/area/deep/thing.jar",
			recurse:   true,
			want:      filepath.Join(target, "deep", "thing.jar"),
		},
		{
			name:      "one level down",
			base:      "/area",
			assetPath: "/area/thing.jar",
			recurse:   true,
			want:      filepath.Join(target, "thing.jar"),
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := pullDest(target, c.base, c.assetPath, c.recurse)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != c.want {
				t.Errorf("pullDest(%q, %q, recurse=%v) = %q, want %q",
					c.base, c.assetPath, c.recurse, got, c.want)
			}
		})
	}
}

// The server chooses the asset path, so it is data. A path that climbs out of
// the target, or that names the target itself, must be refused rather than
// cleaned into somewhere else. The error names the offender.
func TestPullDestRefusesAnAssetPathThatEscapes(t *testing.T) {
	const target = "/tmp/out"

	for _, asset := range []string{
		"/area/../../etc/passwd",
		"/area/.",
		"/area/sub/..",
	} {
		_, err := pullDest(target, "/area", asset, true)
		if err == nil {
			t.Errorf("%q was accepted", asset)
			continue
		}
		if !strings.Contains(err.Error(), strings.TrimPrefix(asset, "/area/")) {
			t.Errorf("%q: the error does not name the path: %v", asset, err)
		}
	}
}

// The positive control. A destination rule that refuses everything is not a
// rule, and the escape check above would pass with one.
func TestPullDestAllowsAnOrdinaryNestedPath(t *testing.T) {
	target := t.TempDir()
	got, err := pullDest(target, "/area", "/area/el7/noarch/pkg-1.2.3.rpm", true)
	if err != nil {
		t.Fatalf("an ordinary path was refused: %v", err)
	}
	want := filepath.Join(target, "el7", "noarch", "pkg-1.2.3.rpm")
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
