package xfer

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/mark-hubers/nxrm-xfer/internal/nexus"
	"github.com/mark-hubers/nxrm-xfer/internal/retry"
)

// A local failure must not be retried.
//
// uploadOnce reported status 0 for a transport error AND for a file that would
// not open, so a permission-denied burned the whole 5s+15s+30s schedule before
// reporting something that could never have succeeded. A fast, clear error
// became an apparent hang.
func TestUnreadableFileIsNotRetried(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := writeRepoJSON(w); err != nil {
			t.Errorf("write: %v", err)
		}
	}))
	defer srv.Close()

	client := nexus.New(srv.URL, "", "")
	// A real schedule, so a retry would be obvious in the elapsed time.
	client.Retry = retry.Default(4)

	p := &Pusher{Client: client, Repository: "r", RepoPath: "area",
		Format: "raw", NoChecksum: true}

	// A path that cannot be opened because it does not exist.
	missing := filepath.Join(t.TempDir(), "not-there.txt")

	start := time.Now()
	err := p.upload(context.Background(), missing,
		map[string]string{"raw.directory": "area"}, "raw.asset1", "not-there.txt")
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("opening a missing file reported success")
	}
	if !errors.Is(err, errLocalFault) {
		t.Errorf("error is not tagged as local: %v", err)
	}
	// The first retry wait alone is five seconds.
	if elapsed > 2*time.Second {
		t.Errorf("took %v - a local failure was retried", elapsed)
	}
}

func writeRepoJSON(w http.ResponseWriter) error {
	_, err := w.Write([]byte(`{"name":"r","format":"raw","type":"hosted"}`))
	return err
}
