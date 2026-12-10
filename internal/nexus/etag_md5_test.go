package nexus

import (
	"context"
	"crypto/md5"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

// Measured on Nexus 3.97.2, 2026-12-09: the content ETag is the MD5 of the
// bytes, 32 hex characters. Before, it was the SHA1, 40. Either is a
// checksum the tool can compare. Anything else is still not trusted.
func TestStatAssetReadsAnETagOfEitherDigest(t *testing.T) {
	body := "zip bytes"
	md5hex := fmt.Sprintf("%x", md5.Sum([]byte(body)))
	for name, tc := range map[string]struct{ etag, wantAlgo, wantValue string }{
		"md5, the shape the server sends now": {`"` + md5hex + `"`, "md5", md5hex},
		"md5, weak validator":                 {`W/"` + md5hex + `"`, "md5", md5hex},
		"sha1, the older shape":               {`"` + sha1hex(body) + `"`, "sha1", sha1hex(body)},
		"not a digest":                        {`"abc-123"`, "", ""},
		"32 characters, not hex":              {`"zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz"`, "", ""},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Etag", tc.etag)
			w.Header().Set("Content-Length", fmt.Sprint(len(body)))
		}))
		a, err := New(srv.URL, "", "").StatAsset(context.Background(), "m2", "/a/thing.zip")
		srv.Close()
		if err != nil || a == nil {
			t.Fatalf("%s: asset=%v err=%v", name, a, err)
		}
		if algo, value := a.Checksum.Best(); algo != tc.wantAlgo || value != tc.wantValue {
			t.Errorf("%s: best checksum is %q %q, want %q %q", name, algo, value, tc.wantAlgo, tc.wantValue)
		}
	}
}
