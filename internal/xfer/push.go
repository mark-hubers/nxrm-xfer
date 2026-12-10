package xfer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mark-hubers/nxrm-xfer/internal/dbg"
	"github.com/mark-hubers/nxrm-xfer/internal/mvn"
	"github.com/mark-hubers/nxrm-xfer/internal/nexus"
	"github.com/mark-hubers/nxrm-xfer/internal/retry"
)

// PushResult reports what happened to one file.
type PushResult struct {
	LocalPath string
	AssetPath string // where it will land, for path-based formats
	Size      int64
	Uploaded  bool
	Skipped   bool
	Refused   bool

	// Would means -Dryrun decided this file would be uploaded. Nothing was
	// sent, and it must not be counted as if it had been.
	Would bool

	// Failed means the bytes were sent and something afterwards said they
	// are not right. Distinct from an error: the transfer completed and the
	// verdict is bad, which is a different thing to recover from.
	Failed bool
	Reason string
	// Both fingerprints are carried out so the table can show them side by
	// side, in whichever algorithm decided - sha256 when the server offers
	// it, else md5. Seeing WHY a file was skipped or sent matters more than
	// the verdict.
	LocalHash  string
	RemoteHash string
	HashAlgo   string

	// LocalModified is the mtime of the source file, shown beside the Nexus
	// timestamp of whatever is already there.
	LocalModified string

	// RemoteModified is when Nexus last recorded the existing asset, empty when
	// there is nothing there yet.
	RemoteModified string
}

// Pusher uploads files, skipping anything already present with the same
// checksum, and shaping the request for whatever format the repository is.
type Pusher struct {
	Client      *nexus.Client
	Repository  string
	RepoPath    string // prefix inside the repository. May be empty.
	UploaderTag string
	DryRun      bool
	NoChecksum  bool
	// Watch controls progress reporting and stall detection.
	Watch

	Debug *dbg.Writer

	// Format is read from the server rather than assumed. The upload API takes
	// different field names per format, so guessing it wrong does not fail
	// cleanly - it either errors or stores the file somewhere unexpected.
	Format string
}

// formBuilder turns one local file into the multipart fields for a format.
//
// An interface rather than a switch, so adding a format is adding a type and
// the compiler tells you what is missing. Taken from the shape of Sonatype's
// own Go client, which models uploads the same way.
type formBuilder interface {
	// build returns the text fields, the key the file content attaches under,
	// the filename to send, and a reason if this file must be skipped.
	build(p *Pusher, localPath, assetDir, fileName string) (fields map[string]string, fileKey, sendName, skip string)
}

type rawForm struct{}

func (rawForm) build(p *Pusher, _, assetDir, fileName string) (map[string]string, string, string, string) {
	f := map[string]string{"raw.directory": assetDir, "raw.asset1.filename": fileName}
	if p.UploaderTag != "" {
		f["raw.tag"] = p.UploaderTag
	}
	return f, "raw.asset1", fileName, ""
}

type yumForm struct{}

func (yumForm) build(p *Pusher, _, assetDir, fileName string) (map[string]string, string, string, string) {
	f := map[string]string{"yum.directory": assetDir, "yum.asset.filename": fileName}
	if p.UploaderTag != "" {
		f["yum.tag"] = p.UploaderTag
	}
	return f, "yum.asset", fileName, ""
}

type maven2Form struct{}

// maven2 is different in kind. There is no filename field: Nexus BUILDS the
// stored name from the coordinates. Wrong coordinates do not fail, they store
// the artifact under a different name and report success - so resolution
// refuses rather than guesses, and a refusal skips the file.
func (maven2Form) build(p *Pusher, _, assetDir, fileName string) (map[string]string, string, string, string) {
	c := mvn.Resolve(assetDir, fileName)
	if !c.Ok {
		return nil, "", "", c.Reason
	}
	return c.UploadForm(p.UploaderTag, false), mvn.AssetField, fileName, ""
}

// builderFor returns the builder for a format, or nil if there is none.
//
// nil means refuse. Uploading with the wrong field names is worse than not
// uploading: the request may succeed and put the file somewhere nobody expects.
func builderFor(format string) formBuilder {
	switch strings.ToLower(format) {
	case "raw":
		return rawForm{}
	case "yum":
		return yumForm{}
	case "maven2":
		return maven2Form{}
	default:
		return nil
	}
}

// SupportedFormats lists what push can handle, so a caller can report coverage
// without reaching into the switch.
func SupportedFormats() []string { return []string{"maven2", "raw", "yum"} }

// AssetPathFor works out where a local file will land.
//
// Separators are normalised to forward slashes because a repository path always
// uses them, whatever the local platform. filepath.Rel does the relative
// calculation, so there is no regex involved - the PowerShell used -replace
// with an unescaped path, which threw on a Windows path where a backslash
// happened to precede an invalid regex escape.
func AssetPathFor(repoPath, localRoot, localFile string) (dir, name string, err error) {
	rel, err := filepath.Rel(localRoot, filepath.Dir(localFile))
	if err != nil {
		return "", "", err
	}
	rel = filepath.ToSlash(rel)
	if rel == "." {
		rel = ""
	}
	// On unix a backslash is an ordinary character in a file or directory
	// name - and NormaliseAssetPath later turns every backslash into a
	// forward slash, because on the server they can only be separators. So a
	// file named `sub\evil.txt` would be SILENTLY RENAMED into a nested path
	// sub/evil.txt, a pull could never bring it back as the file it was, and
	// a directory named `..\x` would smuggle a "../" past a guard that only
	// reads slashes. Refuse instead: this tool does not rename things
	// without saying so. Both cases found by fuzzing. (Walk-derived values
	// only - repoPath is the USER's path below, where a backslash IS a
	// separator, spelled the Windows way, and is converted rather than
	// refused.)
	name = filepath.Base(localFile)
	if strings.Contains(rel, `\`) || strings.Contains(name, `\`) {
		return "", "", fmt.Errorf("%s: a backslash in a file or directory name would become a path separator on the server", localFile)
	}
	// A directory walk never yields these, but this function is exported and
	// its contract says name is ONE element of a real file's path. "." and
	// ".." are positions, not names, and "/" is what filepath.Base returns
	// for a bare root.
	if name == "" || name == "." || name == ".." || name == "/" {
		return "", "", fmt.Errorf("%s does not name a file", localFile)
	}
	// filepath.Rel happily returns "../.." for a file outside localRoot, which
	// would build a repository path nobody asked for. Refuse instead - the
	// same rule pull's safeJoin applies, pointed the other way.
	for _, seg := range strings.Split(rel, "/") {
		if seg == ".." {
			return "", "", fmt.Errorf("%s is outside %s", localFile, localRoot)
		}
	}
	repo := strings.Trim(strings.ReplaceAll(filepath.ToSlash(repoPath), "\\", "/"), "/")
	// A ".." in the USER'S repo path is refused too, not out of walk-escape
	// concern - there is nothing to escape, the user chose the destination -
	// but because a server URL carrying /../ is never what anyone meant:
	// Nexus either rejects it or lands the file somewhere the user did not
	// type. With this, NO ".." segment can reach dir from ANY source, which
	// is a stronger invariant than policing sources one by one. Probed by a
	// Outside review 2026-09-02: "team/../../etc" was accepted verbatim.
	for _, seg := range strings.Split(repo, "/") {
		if seg == ".." {
			return "", "", fmt.Errorf("repository path %q contains a %q segment, which the server would reinterpret", repoPath, "..")
		}
	}
	parts := []string{repo, strings.Trim(rel, "/")}
	joined := strings.Trim(strings.Join(parts, "/"), "/")
	// A loop, because ReplaceAll is single-pass: on a///b it collapses one
	// pair and leaves a//b behind. Found by fuzzing.
	for strings.Contains(joined, "//") {
		joined = strings.ReplaceAll(joined, "//", "/")
	}
	return joined, name, nil
}

// Push uploads one file unless an identical copy is already there.
func (p *Pusher) Push(ctx context.Context, localRoot, localFile string) (PushResult, error) {
	res := PushResult{LocalPath: localFile}

	assetDir, fileName, err := AssetPathFor(p.RepoPath, localRoot, localFile)
	if err != nil {
		return res, fmt.Errorf("working out the repository path for %s: %w", localFile, err)
	}
	res.AssetPath = nexus.NormaliseAssetPath(assetDir + "/" + fileName)

	b := builderFor(p.Format)
	if b == nil {
		res.Refused = true
		res.Reason = fmt.Sprintf("no upload rules for format %q", p.Format)
		return res, nil
	}

	fields, fileKey, sendName, skip := b.build(p, localFile, assetDir, fileName)
	if skip != "" {
		res.Refused = true
		res.Reason = skip
		return res, nil
	}

	info, err := os.Stat(localFile)
	if err != nil {
		return res, err
	}
	res.Size = info.Size()

	// Compare before transferring. For maven2 the stored path comes from the
	// coordinates, so the local layout is the right thing to look up only
	// because resolution already proved the two agree.
	local, err := digestFile(localFile)
	if err != nil {
		return res, err
	}
	existing, err := p.Client.FindAsset(ctx, p.Repository, res.AssetPath)
	if err != nil {
		return res, fmt.Errorf("looking up %s: %w", res.AssetPath, err)
	}
	// The algorithm is the strongest one the EXISTING asset offers; a fresh
	// upload has nothing to compare against yet and defaults to sha256 for
	// the read-back verification below.
	same, algo := false, "sha256"
	var want string
	if existing != nil {
		same, algo, want, _ = match(existing.Checksum, local)
		if algo == "" {
			algo = "sha256"
		}
	}
	res.LocalHash, res.HashAlgo = local.forAlgo(algo), algo
	res.LocalModified = fileModTime(localFile)
	// Both forms: readable for scanning a log, exact for comparing
	// against what the server says it holds.
	p.Debug.Size("local size", res.Size)
	if existing != nil {
		res.RemoteHash = want
		res.RemoteModified = existing.LastModified
	}
	p.Debug.Field2("local "+algo, orNA(res.LocalHash))
	p.Debug.Field2("nexus "+algo, orNA(res.RemoteHash))
	if p.NoChecksum {
		p.Debug.D1(1, "comparison disabled by -DisableMd5Check, uploading regardless")
	}
	if !p.NoChecksum && existing != nil && same {
		res.Skipped = true
		res.Reason = "already there with the same checksum"
		return res, nil
	}

	if p.DryRun {
		res.Would = true
		res.Reason = "would upload"
		return res, nil
	}

	t := p.Debug.Start("upload " + filepath.Base(localFile))
	if err := p.upload(ctx, localFile, fields, fileKey, sendName); err != nil {
		return res, err
	}
	t.DoneBytes(res.Size)
	res.Uploaded = true

	// Read it back and compare.
	//
	// Without this, exit 4 - "bytes moved but the checksum did not match
	// afterwards" - was documented and unreachable for a push: nothing ever set
	// Failed. A code that is documented but not produced is worse than none,
	// which this code says elsewhere in its own comments.
	//
	// Nexus computes the checksum server-side on ingest, so this is one cheap
	// GET against a value the server derived independently of anything we sent.
	// That is a genuinely stronger check than trusting a 204: it catches a
	// truncated body the server accepted, and a proxy that rewrote the payload.
	//
	// -DisableChecksum skips the HASH COMPARISON only. The existence
	// read-back still runs: a release-readiness review built a server that
	// answers 204 WITHOUT READING THE REQUEST BODY, and a NoChecksum push
	// reported Uploaded with zero bytes stored and nothing said. Existence
	// needs no checksums, so the flag's reason ("this server reports
	// checksums wrongly") does not apply to it - and a push that cannot be
	// confirmed at all now says so out loud instead of nothing.
	p.verifyUploaded(ctx, &res, local)
	return res, nil
}

// verifyAttempts and verifyGap bound the wait for the search index.
//
// FindAsset queries the SEARCH api, and Nexus indexes asynchronously after
// ingest. Asking once, immediately, races the indexer.
//
// Variables rather than constants so tests can shrink them. Four real waits per
// test case is a slow suite, and a slow suite gets run less.
var (
	verifyAttempts = 4
	verifyGap      = 750 * time.Millisecond
)

// verifyUploaded re-reads the asset and compares what the server stored.
//
// A verification that cannot be performed is NOT a failure - the upload
// succeeded and only the confirmation is missing, so it is reported as
// unconfirmed rather than turning a good push into a bad one. A verification
// that runs and DISAGREES is a failure.
func (p *Pusher) verifyUploaded(ctx context.Context, res *PushResult, local digest) {
	// previous is what the server held BEFORE this upload, captured by the
	// comparison that decided to upload at all. It is the signature of a stale
	// index, and the reason this can tell lag apart from corruption.
	previous := res.RemoteHash
	waited := time.Duration(verifyAttempts-1) * verifyGap

	var stored *nexus.Asset
	for attempt := 1; ; attempt++ {
		found, err := p.Client.FindAsset(ctx, p.Repository, res.AssetPath)
		if err != nil {
			// Could not ASK. The upload already succeeded, so this costs the
			// confirmation and nothing else.
			res.Reason = "uploaded, but the checksum could not be read back: " + err.Error()
			return
		}
		stored = found

		if found != nil {
			if p.NoChecksum {
				// Checksum comparison is disabled: the asset EXISTING is
				// the whole confirmation available.
				res.Reason = "uploaded and present on the server (checksum comparison disabled)"
				return
			}
			if ok, _, _, _ := match(found.Checksum, local); ok {
				break // confirmed
			}
		}
		if attempt >= verifyAttempts {
			break
		}
		// Not yet. Give the indexer a moment, unless we are being cancelled.
		select {
		case <-time.After(verifyGap):
		case <-ctx.Done():
			res.Reason = "uploaded, verification interrupted"
			return
		}
	}

	if stored == nil {
		// Never appeared. The server accepted the bytes with a 204, so the
		// upload itself is not in doubt - only the confirmation. Reported as
		// unconfirmed rather than failed, because calling a good push corrupt
		// is the more expensive mistake: it starts a recovery nobody needs.
		res.Reason = fmt.Sprintf(
			"uploaded, but it was not searchable after %s - the index may be lagging",
			waited)
		return
	}
	ok, algo, want, got := match(stored.Checksum, local)
	if algo == "" {
		res.Reason = "uploaded, no checksum offered to confirm it"
		return
	}

	res.RemoteHash, res.HashAlgo = want, algo
	res.RemoteModified = stored.LastModified
	res.LocalHash = got

	if ok {
		return // verified
	}

	// It disagrees. WHICH value it disagrees with decides what this means.
	//
	// If the server still reports exactly what it held BEFORE the upload, the
	// index has not caught up - that is lag, not corruption, and it happens on
	// every overwrite, which is this tool's core workflow. Any OTHER value is a
	// real disagreement about bytes that were accepted.
	if previous != "" && strings.EqualFold(want, previous) {
		res.Reason = fmt.Sprintf(
			"uploaded, but the index still shows the previous version after %s",
			waited)
		return
	}

	res.Failed = true
	res.Uploaded = false
	res.Reason = fmt.Sprintf(
		"uploaded, but the server stored a different checksum (%s): sent %s, stored %s",
		algo, got, want)
}

// upload posts the artifact, retrying transient failures.
//
// The retry lives HERE rather than around the HTTP call, because the request
// body is a stream and a stream cannot be replayed. Each attempt calls
// uploadOnce, which opens the file again and builds a fresh multipart writer.
//
// Retrying an upload is safe for these formats: Nexus stores by path for raw
// and yum and by coordinates for maven2, so a repeated upload of identical
// bytes replaces rather than duplicates.
func (p *Pusher) upload(ctx context.Context, localFile string, fields map[string]string, fileKey, sendName string) error {
	attempts := p.Client.Retry.Attempts
	if attempts < 1 {
		attempts = 1
	}
	var lastErr error
	for n := 1; n <= attempts; n++ {
		status, retryAfter, err := p.uploadOnce(ctx, localFile, fields, fileKey, sendName)
		if err == nil {
			return nil
		}
		lastErr = err

		// A LOCAL failure is never transient.
		//
		// uploadOnce used to report status 0 for a transport error and for a
		// missing or unreadable file alike, so a permission-denied burned the
		// whole 5s+15s+30s schedule before reporting something that could never
		// have succeeded. A fast, clear error became an apparent hang.
		if errors.Is(err, errLocalFault) || retry.IsFatal(err) {
			// Two markers for one concept - errLocalFault predates
			// retry.Fatal - and this loop honoured only its own. A Fatal
			// error surfacing here would have been retried as transient.
			return err
		}
		// The transient rule and the wait both come from the retry package.
		// This loop kept its own copies and they had drifted: the status rule
		// was written twice, the wait ignored an already-cancelled context,
		// and a fake http.Response was built just to carry the Retry-After
		// string into Wait.
		total := min(attempts, p.Client.Retry.AttemptsFor(err))
		if !retry.TransientStatus(status) || n >= total {
			return err
		}
		wait := p.Client.Retry.WaitAfter(n, retryAfter)
		p.Client.Retry.Announce(err, wait, n+1, total)
		p.Debug.D1(1, "upload %s failed (%v), retrying in %v  [attempt %d of %d]",
			sendName, err, wait, n+1, total)
		if err := p.Client.Retry.Pause(ctx, wait); err != nil {
			return err
		}
	}
	return lastErr
}

// uploadOnce posts the multipart request, streaming the file rather than
// reading it into memory. A 500MB artifact must not need 500MB of RAM.
//
// It returns the HTTP status alongside the error so the caller can tell a
// transient failure from a permanent one. A transport error reports 0.
func (p *Pusher) uploadOnce(ctx context.Context, localFile string,
	fields map[string]string, fileKey, sendName string) (status int, retryAfter string, err error) {
	f, err := os.Open(localFile)
	if err != nil {
		// LOCAL. Retrying a file that cannot be opened just delays the same
		// error by fifty seconds.
		return 0, "", fmt.Errorf("%w: opening %s: %v", errLocalFault, localFile, err)
	}
	// Read side - a close error after a fully-read upload changes nothing,
	// so it is deliberately dropped.
	defer func() { _ = f.Close() }()

	// WATCHED, from here down. The pipe write blocks when the server stops
	// reading, which is exactly what an upload hang looks like from this side,
	// and the goroutine below would sit in that Write forever.
	//
	// upCancel aborts THIS attempt only. The retry loop above is untouched: a
	// stalled attempt fails, and whether to try again stays the retry policy's
	// decision rather than something this code makes silently.
	upCtx, upCancel := context.WithCancel(ctx)
	defer upCancel()

	size := int64(0)
	if st, serr := f.Stat(); serr == nil {
		size = st.Size()
	}

	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)

	watch := newWatchedWriter(io.Discard, size, "uploading "+sendName,
		p.progressEvery(), p.stallAfter(), p.progressTo(), upCancel)
	defer watch.Close()

	// The writer runs in its own goroutine so the request body streams. Any
	// error is passed to the reader through CloseWithError, so the HTTP call
	// fails rather than sending a truncated body and reporting success.
	sent := make(chan error, 1)
	go func() {
		var werr error
		defer func() {
			// A panic here would otherwise deadlock the reader forever.
			if r := recover(); r != nil {
				werr = fmt.Errorf("panic while building the request: %v", r)
			}
			if werr == nil {
				werr = mw.Close()
			}
			pw.CloseWithError(werr)
			sent <- werr
		}()

		for k, v := range fields {
			if werr = mw.WriteField(k, v); werr != nil {
				return
			}
		}
		var part io.Writer
		if part, werr = mw.CreateFormFile(fileKey, sendName); werr != nil {
			return
		}
		// io.MultiWriter so the bytes are counted as they are handed to the
		// pipe -- which is bytes the HTTP client has actually consumed, not
		// bytes hopefully read from disk.
		_, werr = io.Copy(io.MultiWriter(part, watch), f)
	}()

	// Repository names go through the query encoder. A name containing + or &
	// would otherwise change the meaning of the URL.
	// Base(), not BaseURL: a context-path correction replaces the base at
	// runtime and this is the one write path in the tool. Reading the field
	// meant a corrected path was announced and then ignored here, so every
	// upload 404'd while every comparison succeeded.
	u := fmt.Sprintf("%s/service/rest/v1/components?repository=%s",
		p.Client.Base(), url.QueryEscape(p.Repository))

	req, err := http.NewRequestWithContext(upCtx, http.MethodPost, u, pr)
	if err != nil {
		// The writer goroutine is already running and will block forever on
		// io.Copy if nothing ever reads the pipe. Closing the READ end
		// unblocks it. Without this, every failure here leaks a goroutine and
		// an open file handle.
		pr.CloseWithError(err)
		return 0, "", fmt.Errorf("%w: building the request: %v", errLocalFault, err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Accept", "application/json")
	if !p.Client.Anonymous() {
		req.SetBasicAuth(p.Client.Username, p.Client.Password)
	}

	resp, err := p.Client.HTTP.Do(req)
	if err != nil {
		// Transport. Worth another attempt.
		pr.CloseWithError(err)
		return 0, "", err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))

	// 204 is success. Anything else is a failure and must be reported as one -
	// the PowerShell exited 0 even on a 400, so a build box saw success.
	if resp.StatusCode != http.StatusNoContent {
		// ClassifyBody, because Nexus puts its content-selector refusals on
		// a 400 whose BODY says "Not authorized" - the status alone reads as
		// a plain bad request and exited 1 for what is an auth answer.
		return resp.StatusCode, resp.Header.Get("Retry-After"),
			nexus.ClassifyBody(resp.StatusCode, string(body),
				"uploading %s: HTTP %d %s",
				filepath.Base(localFile), resp.StatusCode, strings.TrimSpace(string(body)))
	}
	// A 204 only counts when the whole file went out. Something that answers
	// before reading the body closes the pipe under the writer, and that
	// shows up here. Status 0, so it is retried like any other cut.
	select {
	case werr := <-sent:
		if werr != nil {
			return 0, "", fmt.Errorf("uploading %s: the server answered HTTP 204 "+
				"before the whole file was sent: %v", filepath.Base(localFile), werr)
		}
	case <-upCtx.Done():
		return 0, "", upCtx.Err()
	}
	return resp.StatusCode, "", nil
}

// errLocalFault marks a failure that happened before anything left this
// machine: a file that will not open, a request that will not build.
//
// It exists so upload() can tell those apart from a transport error. Both used
// to arrive as status 0, so a permission-denied burned the whole 5s+15s+30s
// retry schedule before reporting something that could never have succeeded.
var errLocalFault = errors.New("local failure")
