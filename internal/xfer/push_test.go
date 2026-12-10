package xfer

import (
	"context"
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mark-hubers/nxrm-xfer/internal/nexus"
)

// capture records what a POST actually contained, so tests assert on the WIRE
// rather than on the code's own opinion of what it sent.
type capture struct {
	fields   map[string]string
	fileKey  string
	fileName string
	fileLen  int
	posts    int
}

func pushServer(t *testing.T, cap *capture, existing []nexus.Asset, status int) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The verify chain now HEADs the content endpoint as a fallback;
		// this fake exists to capture the multipart FORM and must not
		// assert form headers on requests that never carry one.
		if r.Method == http.MethodHead || strings.HasPrefix(r.URL.Path, "/repository/") {
			http.NotFound(w, r)
			return
		}
		if r.Method == http.MethodGet {
			out := struct {
				Items []nexus.Asset `json:"items"`
			}{}
			if name := r.URL.Query().Get("name"); name != "" {
				for _, a := range existing {
					if a.Path == name {
						out.Items = append(out.Items, a)
					}
				}
			}
			if err := json.NewEncoder(w).Encode(out); err != nil {
				t.Errorf("encoding: %v", err)
			}
			return
		}

		cap.posts++
		_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil {
			t.Errorf("bad content type: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mr := multipart.NewReader(r.Body, params["boundary"])
		cap.fields = map[string]string{}
		for {
			part, err := mr.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Errorf("reading part: %v", err)
				break
			}
			data, _ := io.ReadAll(part)
			if part.FileName() != "" {
				cap.fileKey = part.FormName()
				cap.fileName = part.FileName()
				cap.fileLen = len(data)
			} else {
				cap.fields[part.FormName()] = string(data)
			}
		}
		w.WriteHeader(status)
	}))
}

func writeTemp(t *testing.T, dir, rel, content string) string {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestPushRawSendsTheRightFields(t *testing.T) {
	cap := &capture{}
	srv := pushServer(t, cap, nil, http.StatusNoContent)
	defer srv.Close()

	root := t.TempDir()
	file := writeTemp(t, root, "sub/thing.txt", "payload")

	p := &Pusher{Client: nexus.New(srv.URL, "", ""), Repository: "r",
		// These tests capture the multipart FORM. The fake does not serve
		// assets back, so read-after-write verification has nothing to
		// read. Verification has its own test, with a fake that does.
		NoChecksum: true,
		RepoPath:   "area", Format: "raw", UploaderTag: "tag1"}
	res, err := p.Push(context.Background(), root, file)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !res.Uploaded {
		t.Fatalf("not uploaded: %s", res.Reason)
	}
	if cap.fields["raw.directory"] != "area/sub" {
		t.Errorf("raw.directory = %q, want area/sub", cap.fields["raw.directory"])
	}
	if cap.fields["raw.asset1.filename"] != "thing.txt" {
		t.Errorf("raw.asset1.filename = %q", cap.fields["raw.asset1.filename"])
	}
	if cap.fields["raw.tag"] != "tag1" {
		t.Errorf("raw.tag = %q", cap.fields["raw.tag"])
	}
	if _, present := cap.fields["yum.tag"]; present {
		t.Error("a raw push carried a yum.tag field")
	}
	if cap.fileKey != "raw.asset1" {
		t.Errorf("file attached under %q, want raw.asset1", cap.fileKey)
	}
	if cap.fileLen != len("payload") {
		t.Errorf("file length %d, want %d", cap.fileLen, len("payload"))
	}
}

func TestPushYumUsesYumFieldNames(t *testing.T) {
	cap := &capture{}
	srv := pushServer(t, cap, nil, http.StatusNoContent)
	defer srv.Close()

	root := t.TempDir()
	file := writeTemp(t, root, "el7/noarch/pkg.rpm", "rpmdata")

	p := &Pusher{Client: nexus.New(srv.URL, "", ""), Repository: "r", RepoPath: "area", Format: "yum"}
	if _, err := p.Push(context.Background(), root, file); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cap.fields["yum.directory"] != "area/el7/noarch" {
		t.Errorf("yum.directory = %q", cap.fields["yum.directory"])
	}
	if cap.fileKey != "yum.asset" {
		t.Errorf("file attached under %q, want yum.asset", cap.fileKey)
	}
	// The raw names must NOT appear, or the format branch is not doing anything.
	if _, ok := cap.fields["raw.directory"]; ok {
		t.Error("raw fields sent to a yum repository")
	}
}

func TestPushMaven2SendsCoordinatesAndNoFilename(t *testing.T) {
	cap := &capture{}
	srv := pushServer(t, cap, nil, http.StatusNoContent)
	defer srv.Close()

	root := t.TempDir()
	file := writeTemp(t, root, "com/example/foo/1.2.3/foo-1.2.3-sources.jar", "jar")

	p := &Pusher{Client: nexus.New(srv.URL, "", ""), Repository: "r", RepoPath: "", Format: "maven2"}
	if _, err := p.Push(context.Background(), root, file); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := map[string]string{
		"maven2.groupId":           "com.example",
		"maven2.artifactId":        "foo",
		"maven2.version":           "1.2.3",
		"maven2.asset1.extension":  "jar",
		"maven2.asset1.classifier": "sources",
	}
	for k, v := range want {
		if cap.fields[k] != v {
			t.Errorf("%s = %q, want %q", k, cap.fields[k], v)
		}
	}
	// The field that does not exist in the API.
	if _, ok := cap.fields["maven2.asset1.filename"]; ok {
		t.Error("sent maven2.asset1.filename, which the API does not accept")
	}
}

func TestPushRefusesAMaven2FileThatDoesNotMatchItsCoordinates(t *testing.T) {
	cap := &capture{}
	srv := pushServer(t, cap, nil, http.StatusNoContent)
	defer srv.Close()

	root := t.TempDir()
	// Sidecar and a mismatched name. Both must be refused, and crucially NOTHING
	// may be posted - a refusal that still uploads is not a refusal.
	for _, rel := range []string{
		"com/example/foo/1.2.3/foo-1.2.3.jar.md5",
		"com/example/foo/1.2.3/wrong-name.jar",
	} {
		file := writeTemp(t, root, rel, "x")
		p := &Pusher{Client: nexus.New(srv.URL, "", ""), Repository: "r", Format: "maven2"}
		res, err := p.Push(context.Background(), root, file)
		if err != nil {
			t.Fatalf("unexpected error for %s: %v", rel, err)
		}
		if !res.Refused {
			t.Errorf("%s was not refused", rel)
		}
		if res.Reason == "" {
			t.Errorf("%s refused with no reason", rel)
		}
	}
	if cap.posts != 0 {
		t.Errorf("refused files still produced %d POST(s)", cap.posts)
	}
}

func TestPushSkipsWhenChecksumMatches(t *testing.T) {
	content := "already uploaded"
	// md5 of the content, as the server would report it.
	existing := []nexus.Asset{{
		Path:     "/area/sub/thing.txt",
		Checksum: nexus.Checksum{MD5: md5of([]byte(content))},
	}}
	cap := &capture{}
	srv := pushServer(t, cap, existing, http.StatusNoContent)
	defer srv.Close()

	root := t.TempDir()
	file := writeTemp(t, root, "sub/thing.txt", content)

	p := &Pusher{Client: nexus.New(srv.URL, "", ""), Repository: "r", RepoPath: "area", Format: "raw"}
	res, err := p.Push(context.Background(), root, file)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !res.Skipped {
		t.Fatalf("did not skip an identical file: %s", res.Reason)
	}
	if cap.posts != 0 {
		t.Errorf("a skipped file still produced %d POST(s)", cap.posts)
	}
}

func TestPushUploadsWhenChecksumDiffers(t *testing.T) {
	existing := []nexus.Asset{{
		Path:     "/area/sub/thing.txt",
		Checksum: nexus.Checksum{MD5: md5of([]byte("the old content"))},
	}}
	cap := &capture{}
	srv := pushServer(t, cap, existing, http.StatusNoContent)
	defer srv.Close()

	root := t.TempDir()
	file := writeTemp(t, root, "sub/thing.txt", "the new content")

	p := &Pusher{Client: nexus.New(srv.URL, "", ""), Repository: "r", RepoPath: "area", Format: "raw"}
	res, err := p.Push(context.Background(), root, file)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.Skipped {
		t.Fatal("skipped a changed file - a stale artifact would persist")
	}
	if cap.posts != 1 {
		t.Errorf("changed file produced %d POST(s), want 1", cap.posts)
	}
}

func TestPushReportsAFailedUpload(t *testing.T) {
	// The PowerShell exited 0 on a 400, so a build box saw success.
	cap := &capture{}
	srv := pushServer(t, cap, nil, http.StatusBadRequest)
	defer srv.Close()

	root := t.TempDir()
	file := writeTemp(t, root, "thing.txt", "x")

	p := &Pusher{Client: nexus.New(srv.URL, "", ""), Repository: "r", Format: "raw"}
	res, err := p.Push(context.Background(), root, file)
	if err == nil {
		t.Fatal("a 400 response did not produce an error")
	}
	if res.Uploaded {
		t.Error("a failed upload was reported as uploaded")
	}
}

func TestPushRefusesAnUnknownFormat(t *testing.T) {
	cap := &capture{}
	srv := pushServer(t, cap, nil, http.StatusNoContent)
	defer srv.Close()

	root := t.TempDir()
	file := writeTemp(t, root, "thing.txt", "x")

	p := &Pusher{Client: nexus.New(srv.URL, "", ""), Repository: "r", Format: "npm"}
	res, err := p.Push(context.Background(), root, file)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !res.Refused {
		t.Fatal("an unsupported format was not refused")
	}
	if cap.posts != 0 {
		t.Error("an unsupported format still posted - it could land anywhere")
	}
}

func TestAssetPathForHandlesSeparatorsAndMetacharacters(t *testing.T) {
	// The PowerShell used -replace with an unescaped path, which threw on a
	// Windows path and silently misbehaved on one containing ( ) or +.
	// filepath.Rel has no regex, so neither can happen.
	root := t.TempDir()
	tricky := filepath.Join(root, "build (v2)", "a+b")
	if err := os.MkdirAll(tricky, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(tricky, "thing.jar")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	dir, name, err := AssetPathFor("area", root, file)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if dir != "area/build (v2)/a+b" {
		t.Errorf("dir = %q, want area/build (v2)/a+b", dir)
	}
	if name != "thing.jar" {
		t.Errorf("name = %q", name)
	}
	// This assertion only does real work when the test runs ON Windows. On a
	// unix host filepath.Join produces forward slashes, so nothing is
	// converted and it passes without exercising the conversion. The Windows
	// binary is built and shipped and has never been run.
	if strings.Contains(dir, `\`) {
		t.Errorf("a backslash survived into a repository path: %q", dir)
	}
}

func TestAssetPathForEmptyRepoPath(t *testing.T) {
	// maven2 requires an empty repository path, since the coordinates decide
	// where it lands. The result must not start with a stray slash.
	root := t.TempDir()
	file := writeTemp(t, root, "com/example/foo/1.2.3/foo-1.2.3.jar", "x")
	dir, _, err := AssetPathFor("", root, file)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if dir != "com/example/foo/1.2.3" {
		t.Errorf("dir = %q, want com/example/foo/1.2.3", dir)
	}
}

// A file outside the source root must be refused, not turned into a repository
// path containing "..". filepath.Rel returns that happily; we must not.
func TestAssetPathForRefusesAPathOutsideTheRoot(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "inside")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := writeTemp(t, base, "elsewhere/thing.jar", "x")

	if _, _, err := AssetPathFor("area", root, outside); err == nil {
		t.Error("a file outside the source root was accepted")
	}

	// Control: a file INSIDE must still work, or the refusal above proves
	// nothing about discrimination.
	inside := writeTemp(t, root, "sub/thing.jar", "x")
	dir, _, err := AssetPathFor("area", root, inside)
	if err != nil {
		t.Fatalf("a file inside the root was refused: %v", err)
	}
	if dir != "area/sub" {
		t.Errorf("dir = %q, want area/sub", dir)
	}
}

// The yum twin of the raw field test. The two form builders inject the tag
// independently, and until this test only the raw side was pinned - a drift
// in the yum builder's tag handling would have passed the suite.
func TestPushYumSendsTheRightFields(t *testing.T) {
	cap := &capture{}
	srv := pushServer(t, cap, nil, http.StatusNoContent)
	defer srv.Close()

	root := t.TempDir()
	file := writeTemp(t, root, "el9/thing.rpm", "payload")

	p := &Pusher{Client: nexus.New(srv.URL, "", ""), Repository: "r",
		NoChecksum: true,
		RepoPath:   "area", Format: "yum", UploaderTag: "tag1"}
	res, err := p.Push(context.Background(), root, file)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !res.Uploaded {
		t.Fatalf("not uploaded: %s", res.Reason)
	}
	if cap.fields["yum.directory"] != "area/el9" {
		t.Errorf("yum.directory = %q, want area/el9", cap.fields["yum.directory"])
	}
	if cap.fields["yum.asset.filename"] != "thing.rpm" {
		t.Errorf("yum.asset.filename = %q", cap.fields["yum.asset.filename"])
	}
	if cap.fields["yum.tag"] != "tag1" {
		t.Errorf("yum.tag = %q", cap.fields["yum.tag"])
	}
	if cap.fileKey != "yum.asset" {
		t.Errorf("file attached under %q, want yum.asset", cap.fileKey)
	}
}
