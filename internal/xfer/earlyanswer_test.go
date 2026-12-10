package xfer

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/mark-hubers/nxrm-xfer/internal/nexus"
)

// A server, or something in front of it, can answer before it has read the
// file. Whatever it answers, the attempt must end cleanly: nothing left
// running, and a 204 for a file that was not all sent is not a success.
func TestUploadAnsweredBeforeTheFileWasRead(t *testing.T) {
	file := filepath.Join(t.TempDir(), "big.bin")
	if err := os.WriteFile(file, make([]byte, 32<<20), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, status := range []int{http.StatusNoContent, http.StatusBadRequest} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Connection", "close")
			w.WriteHeader(status)
		}))
		p := &Pusher{Client: nexus.New(srv.URL, "", ""), Repository: "r", RepoPath: "area", Format: "raw"}

		before := runtime.NumGoroutine()
		got, _, err := p.uploadOnce(context.Background(), file,
			map[string]string{"raw.directory": "area"}, "raw.asset1", "big.bin")
		t.Logf("server said %d before reading: uploadOnce status=%d err=%v", status, got, err)

		if status == http.StatusNoContent && err == nil {
			t.Errorf("HTTP 204 for a file the server never read was reported as a success")
		}
		srv.Close()
		p.Client.HTTP.CloseIdleConnections()
		left := 0
		for i := 0; i < 40; i++ {
			if left = runtime.NumGoroutine() - before; left <= 0 {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		if left > 0 {
			t.Errorf("after HTTP %d, %d goroutine(s) were still running two seconds later", status, left)
		}
	}
}
