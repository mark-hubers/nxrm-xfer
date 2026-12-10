package xfer

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mark-hubers/nxrm-xfer/internal/fakesocks"
	"github.com/mark-hubers/nxrm-xfer/internal/nexus"
	"github.com/mark-hubers/nxrm-xfer/internal/retry"
)

// The upload loop keeps its own retry, so it needs its own check that a
// connect that gets no answer is tried twice and not -Retry times.
func TestAnUploadThatGetsNoAnswerIsTriedTwice(t *testing.T) {
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")
	client := nexus.New("http://nexus.example.com", "", "")
	proxy := "socks5h://" + fakesocks.Failing(t, fakesocks.HostUnreachable)
	if err := client.SetProxy(proxy, "", nil); err != nil {
		t.Fatal(err)
	}
	var heard []int
	client.Retry = retry.Policy{
		Attempts: 4,
		Schedule: []time.Duration{time.Millisecond},
		Max:      time.Second,
		Notify:   func(_ string, _ time.Duration, next, total int) { heard = append(heard, next, total) },
	}
	file := filepath.Join(t.TempDir(), "thing.txt")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	p := &Pusher{Client: client, Repository: "r", RepoPath: "area", Format: "raw", NoChecksum: true}

	err := p.upload(context.Background(), file,
		map[string]string{"raw.directory": "area"}, "raw.asset1", "thing.txt")
	if err == nil {
		t.Fatal("an upload through a proxy that cannot get through succeeded")
	}
	if len(heard) != 2 || heard[0] != 2 || heard[1] != 2 {
		t.Errorf("Notify heard (next, total) %v; want one retry, attempt 2 of 2", heard)
	}
}
