package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A guard against the whole CLASS, not just the one bug.
//
// The context-path correction replaces the base URL at runtime. Every request
// has to read it through Base(); anything reading the BaseURL field directly
// silently ignores the correction. The upload path did exactly that, so a push
// against a wrong -RepoServerUrl announced "Using https://host/nexus for this
// run" and then POSTed every file to the uncorrected base.
//
// It hid well: files that compared equal still skipped, so a run where nothing
// had changed exited 0 and looked healthy. It surfaced only when content
// actually changed.
//
// Two independent reviewers found it. Neither a unit test nor an end-to-end
// test would have, because both would have been written against a server where
// the base was already right. This reads the source instead, which is the only
// thing that can see "used the wrong accessor".
func TestNothingOutsideTheNexusPackageReadsBaseURLDirectly(t *testing.T) {
	// sameHost compares hostname, scheme and port, and a context-path
	// correction never changes any of them. Those reads are correct and
	// deliberate.
	allowed := map[string]bool{
		"internal/xfer/pull.go": true,
	}

	var offenders []string
	err := filepath.Walk(".", func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() || !strings.HasSuffix(path, ".go") {
			return nil
		}
		if strings.HasSuffix(path, "_test.go") {
			return nil
		}
		// Inside the nexus package the field is the configured value and
		// reading it is the point.
		if strings.HasPrefix(filepath.ToSlash(path), "internal/nexus/") {
			return nil
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if !strings.Contains(string(body), ".BaseURL") {
			return nil
		}
		if allowed[filepath.ToSlash(path)] {
			return nil
		}
		offenders = append(offenders, filepath.ToSlash(path))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	if len(offenders) > 0 {
		t.Errorf("these read Client.BaseURL directly and so ignore a "+
			"context-path correction; use Client.Base(): %v", offenders)
	}
}
