package xfer

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/mark-hubers/nxrm-xfer/internal/nexus"
)

// The same-host guard, WIRED, with a credential in play.
//
// sameHost() was tested only as a pure function, and every Puller-level test
// used an anonymous client - so neither failure direction was detectable.
// Remove the guard and the password goes to whatever host the server names in
// DownloadURL, which is the exact leak the guard exists to stop. Remove the
// SetBasicAuth call instead and every authenticated pull breaks. The suite
// stayed green both ways.
func TestDownloadSendsTheCredentialOnlyToItsOwnHost(t *testing.T) {
	const body = "the artifact bytes"
	sum := md5.Sum([]byte(body))
	bodyMD5 := hex.EncodeToString(sum[:])

	// An UNRELATED host, standing in for wherever a compromised or
	// misconfigured server might point DownloadURL.
	var elsewhereAuth string
	elsewhere := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			elsewhereAuth = r.Header.Get("Authorization")
			if _, err := w.Write([]byte(body)); err != nil {
				t.Errorf("write: %v", err)
			}
		}))
	defer elsewhere.Close()

	// The API host itself, also serving the bytes.
	var ownAuth string
	own := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			ownAuth = r.Header.Get("Authorization")
			if _, err := w.Write([]byte(body)); err != nil {
				t.Errorf("write: %v", err)
			}
		}))
	defer own.Close()

	pull := func(t *testing.T, downloadURL string) {
		t.Helper()
		p := &Puller{
			Client: nexus.New(own.URL, "svc-account", "the-password"),
		}
		asset := &nexus.Asset{
			Path:        "/area/thing.jar",
			DownloadURL: downloadURL,
			FileSize:    int64(len(body)),
		}
		asset.Checksum.MD5 = bodyMD5
		res, err := p.Pull(context.Background(),
			asset, filepath.Join(t.TempDir(), "thing.jar"))
		if err != nil {
			t.Fatalf("pull: %v", err)
		}
		if res.Failed {
			t.Fatalf("pull failed: %s", res.Reason)
		}
	}

	t.Run("its own host gets the credential", func(t *testing.T) {
		pull(t, own.URL+"/dl/area/thing.jar")
		if ownAuth == "" {
			// The guard is too wide: authenticated pulls are broken.
			t.Error("no Authorization header reached the download on the API host")
		}
	})

	t.Run("any other host gets nothing", func(t *testing.T) {
		pull(t, elsewhere.URL+"/dl/area/thing.jar")
		if elsewhereAuth != "" {
			t.Error("the credential was sent to a host the server chose")
		}
	})
}
