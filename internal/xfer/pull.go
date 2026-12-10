// Package xfer moves files between a local directory and Nexus, and decides
// when not to move them at all.
//
// The rule the whole tool is built on: never transfer a file without first
// proving it needs transferring. Hash both ends, compare, skip if they match.
//
// That is not only about speed. A blind re-upload rewrites lastModified, so the
// timestamp stops being able to answer "when did this last really change"
// during an incident. It rewrites the uploader record, so provenance follows the
// last pipeline run rather than whoever produced the content. It churns the blob
// store, and it floods the audit stream with writes that did nothing.
package xfer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"time"

	"github.com/mark-hubers/nxrm-xfer/internal/dbg"
	"github.com/mark-hubers/nxrm-xfer/internal/nexus"
	"github.com/mark-hubers/nxrm-xfer/internal/retry"
)

// PullResult reports what happened to one file.
type PullResult struct {
	AssetPath string
	LocalPath string
	Size      int64
	Skipped   bool   // already present with a matching checksum
	Failed    bool   // downloaded but did not verify, and was removed
	Reason    string // why it was skipped or failed
	LocalHash string // what was on disk before the decision, in the compared algorithm
	HashAlgo  string // which algorithm decided: sha256 when the server offers it, else md5

	// Downloaded says the bytes actually landed, and it is set in exactly one
	// place: after the rename that publishes them.
	//
	// It did not used to exist. Success was "none of the above", so the
	// converter's DEFAULT branch was the success path - the arrangement the
	// Outcome type was written to get rid of. Anything that returned early
	// without setting a flag was reported as a completed download, which is
	// how -Dryrun came to claim files it had never fetched.
	Downloaded bool

	// Would means -Dryrun decided this file would be downloaded. Nothing was
	// fetched, and it must not be counted as if it had been.
	Would bool

	// LocalModified is the mtime of the file on disk, shown beside the Nexus
	// timestamp. Seeing both is how a file that genuinely changed is told apart
	// from one that was merely pushed again.
	LocalModified string
}

// FileMD5 hashes a local file with md5 alone. Returns an empty string if the
// file is absent, which is a normal answer rather than an error: "not there"
// is exactly what the caller needs to know. The transfer paths use digestFile
// (both algorithms, one read); this remains for callers that need md5 only.
func FileMD5(path string) (string, error) {
	d, err := digestFile(path)
	return d.MD5, err
}

// Puller downloads assets, skipping anything already local with the same
// checksum, and verifies what it wrote.
type Puller struct {
	Client *nexus.Client
	// DryRun reports what would happen and touches nothing. Unlike the
	// PowerShell it needs no credential to do so, because a dry run whose whole
	// job is to be safe should be runnable before secrets are set up.
	DryRun bool

	// NoChecksum transfers everything without comparing first. For when the
	// comparison is suspected of being wrong and you want the bytes regardless.
	// The post-download verification still runs - that one is about whether the
	// transfer succeeded, which is a different question from whether it was
	// needed.
	NoChecksum bool

	// Watch controls progress reporting and stall detection.
	Watch

	Debug *dbg.Writer
}

// Pull fetches one asset into localPath unless the local copy already matches.
//
// The download streams through the hash as it is written, so verification costs
// no extra read. On a 500MB artifact the PowerShell has to read the file back a
// second time to check it; this does not.
//
// It writes to a .part file and only renames once the checksum matches. A
// failed transfer therefore never leaves a corrupt file under the real name,
// where the next run would compare against the corruption and call it current.
func (p *Puller) Pull(ctx context.Context, asset *nexus.Asset, localPath string) (PullResult, error) {
	res := PullResult{AssetPath: asset.Path, LocalPath: localPath, Size: asset.FileSize}

	local, err := digestFile(localPath)
	if err != nil {
		return res, fmt.Errorf("hashing %s: %w", localPath, err)
	}

	same, algo, want, got := match(asset.Checksum, local)
	if algo == "" {
		// The server offered no checksum at all; treat like no local match.
		algo, got = "md5", local.MD5
	}
	res.LocalHash, res.HashAlgo = got, algo
	res.LocalModified = fileModTime(localPath)
	p.Debug.Size("nexus size", asset.FileSize)
	p.Debug.Field2("local "+algo, orNA(got))
	p.Debug.Field2("nexus "+algo, orNA(want))
	if p.NoChecksum {
		p.Debug.D1(1, "comparison disabled by -DisableMd5Check, transferring regardless")
	}
	if !p.NoChecksum && got != "" && same {
		res.Skipped = true
		res.Reason = "local copy has the same checksum"
		return res, nil
	}
	// Say why it is NOT skipping. "Why did it re-download that" is the question
	// a log usually cannot answer, and it is the one most often asked.
	switch {
	case p.NoChecksum:
		p.Debug.WhyNot("skip", "comparison disabled", "-DisableMd5Check", "enabled comparison")
	case got == "":
		p.Debug.WhyNot("skip", "no local copy", "nothing on disk", "a matching file")
	default:
		p.Debug.WhyNot("skip", "checksums differ ("+algo+")", got, want)
	}

	if p.DryRun {
		res.Would = true
		res.Reason = "would download"
		return res, nil
	}

	if err := os.MkdirAll(filepath.Dir(localPath), 0o755); err != nil {
		return res, fmt.Errorf("creating directory for %s: %w", localPath, err)
	}

	t := p.Debug.Start("download " + filepath.Base(localPath))
	// One name for the temporary file, and one way to remove it. It was
	// spelled out six times, with removal in two styles.
	part := localPath + ".part"
	removePart := func() {
		if err := os.Remove(part); err != nil && !os.IsNotExist(err) {
			p.Debug.D1(1, "could not remove %s: %v", part, err)
		}
	}

	written, gotDigest, err := p.downloadRetryingCuts(ctx, asset, part)
	t.DoneBytes(written)
	if err != nil {
		removePart()
		return res, err
	}
	res.Size = written

	// Verify against the checksum Nexus gave BEFORE the transfer. This catches a
	// truncated transfer, an error page saved as an artifact, and a proxy login
	// page - the failures that actually happen on a large file.
	//
	// Not every format reports md5. When the server offered nothing to check
	// against, refusing the file would block a legitimate download, so this
	// accepts it and says so.
	verified, vAlgo, vWant, vGot := match(asset.Checksum, gotDigest)
	if vAlgo == "" {
		// No checksum to compare, so fall back to the SIZE Nexus reported.
		//
		// Refusing the file outright would block a legitimate download from a
		// format that does not publish md5. But renaming it into place with no
		// check at all published a truncated transfer as a complete file - and
		// truncation is the failure that actually happens on a large download.
		//
		// Size is a weaker check than a checksum and a far better one than
		// nothing: it catches the dropped connection and the error page saved
		// as an artifact.
		verdict := describeUnverified(asset.FileSize, written)
		res.Reason = verdict.reason
		if verdict.failed {
			removePart()
			res.Failed = true
			return res, nil
		}
	} else if !verified {
		removePart()
		res.Failed = true
		res.Reason = fmt.Sprintf("checksum mismatch (%s): nexus %s, got %s", vAlgo, vWant, vGot)
		return res, nil
	}

	if err := os.Rename(part, localPath); err != nil {
		removePart()
		return res, fmt.Errorf("publishing %s: %w", localPath, err)
	}
	// Set HERE and nowhere else: after the rename, which is the moment the
	// bytes become the real file.
	res.Downloaded = true
	return res, nil
}

// downloadRetryingCuts is download, run again from byte zero when the
// connection fails after the response began - the failure a large file
// actually has, and one retry.Do inside download cannot see. Both share one
// budget: -Retry N is at most N requests, whatever mix of failures uses
// them. download starts each attempt from an empty dest.
func (p *Puller) downloadRetryingCuts(ctx context.Context, asset *nexus.Asset, dest string) (int64, digest, error) {
	policy := p.Client.Retry
	total := max(policy.Attempts, 1)
	left := total
	for {
		budget := policy
		budget.Attempts = left
		sent := 0
		written, got, err := p.download(ctx, asset, dest, budget, &sent)
		left -= sent
		var cut *errBodyCut
		if !errors.As(err, &cut) || left < 1 {
			return written, got, err
		}
		used := total - left
		wait := policy.Wait(used, nil)
		p.Debug.D1(1, "download %s: %v, retrying in %v  [attempt %d of %d]",
			asset.Path, err, wait.Round(time.Millisecond), used+1, total)
		if err := policy.Pause(ctx, wait); err != nil {
			return written, got, err
		}
	}
}

// errBodyCut is a download whose connection failed mid-body.
type errBodyCut struct{ err error }

func (e *errBodyCut) Error() string { return "download cut off: " + e.err.Error() }
func (e *errBodyCut) Unwrap() error { return e.err }

// readErrRecorder keeps the error its reader returned, so a failed copy can
// tell the network failing from the local disk failing. Only the first is
// worth retrying.
type readErrRecorder struct {
	r   io.Reader
	err error
}

func (r *readErrRecorder) Read(b []byte) (int, error) {
	n, err := r.r.Read(b)
	if err != nil && err != io.EOF {
		r.err = err
	}
	return n, err
}

// download streams the asset to dest, hashing as it writes (both algorithms,
// one pass), and returns the bytes written and the digest of what landed.
//
// policy bounds the request retries; sent reports how many requests went out.
func (p *Puller) download(ctx context.Context, asset *nexus.Asset, dest string,
	policy retry.Policy, sent *int) (int64, digest, error) {
	// THE CANCEL IS CREATED BEFORE THE REQUEST, and that ordering is the whole
	// fix.
	//
	// The first version built it after the response came back and then did
	// resp.Request = resp.Request.WithContext(dlCtx), which does NOTHING: the
	// request has already been sent, and reassigning the field afterwards does
	// not rebind the live connection. The body stayed tied to the original
	// context, so cancelling reached nothing and a stalled download hung for
	// the full test timeout.
	//
	// The unit tests missed it because they drive an io.Pipe, where no context
	// is involved at all. Only a real HTTP body exposed it - which is why the
	// 500 MB stall test exists.
	dlCtx, dlCancel := context.WithCancel(ctx)
	defer dlCancel()

	// Built inside the retry closure below, one per attempt. See client.do for
	// why: the retry contract is a constructor, not a request.
	newRequest := func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(dlCtx, http.MethodGet, asset.DownloadURL, nil)
		if err != nil {
			return nil, err
		}
		return req, nil
	}
	req, err := newRequest()
	if err != nil {
		return 0, digest{}, err
	}
	if !p.Client.Anonymous() {
		// Checked before the password is attached. See sameHost.
		if sameHost(p.Client.BaseURL, asset.DownloadURL) {
			req.SetBasicAuth(p.Client.Username, p.Client.Password)
		} else {
			fmt.Fprintf(os.Stderr,
				"   -WARNING- the server gave a download URL on a different host or scheme.\n"+
					"             No credential was sent. api=%s download=%s\n",
				hostOf(p.Client.BaseURL), hostOf(asset.DownloadURL))
		}
	}

	// The file is written to a .part and renamed, so a retried download starts
	// clean rather than appending to a half-written file.
	resp, err := retry.Do(ctx, policy, p.Debug, "download "+asset.Path,
		func() (*http.Response, error) {
			*sent++
			fresh, err := newRequest()
			if err != nil {
				// Local, and permanent. See client.do.
				return nil, retry.Fatal(err)
			}
			fresh.Header = req.Header.Clone()
			return p.Client.HTTP.Do(fresh)
		})
	if err != nil {
		return 0, digest{}, err
	}
	defer resp.Body.Close()

	// Check the status BEFORE writing anything. The PowerShell used
	// Invoke-WebRequest -OutFile, which returns nothing on PowerShell 7, so its
	// status check compared against null and never fired - which is how an error
	// body ended up on disk named as the artifact.
	if resp.StatusCode != http.StatusOK {
		return 0, digest{}, nexus.Classify(resp.StatusCode,
			"downloading %s: HTTP %d", asset.Path, resp.StatusCode)
	}

	// Not os.Create: opening by name follows a symlink, and a cloned target
	// can carry thing.jar.part -> ~/.zshrc. Removing the name drops a link
	// without touching what it points at, and O_EXCL refuses anything that
	// appears in its place. A retry comes back here, so each attempt still
	// starts from an empty file.
	if err := os.Remove(dest); err != nil && !os.IsNotExist(err) {
		return 0, digest{}, err
	}
	f, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return 0, digest{}, err
	}
	// The deferred close is the failure-path safety net and its error is
	// deliberately dropped - the success path closes EXPLICITLY below and
	// checks, because this file is being WRITTEN: the digest is computed on
	// the writer side, so a close that failed to land bytes would not be
	// caught by the checksum compare, and the caller would rename a short
	// file into place believing it verified.
	defer func() { _ = f.Close() }()

	h := newDigestWriter()

	// WATCHED. The copy is wrapped so a download that stops moving is ended
	// with an error that says so, and a long healthy one reports progress
	// instead of looking hung.
	//
	// dlCancel, not the parent ctx: cancelling here must abort THIS download
	// and nothing else. The request was built from ctx, so cancelling the
	// derived context unblocks the Read inside io.Copy.
	pw := newWatchedWriter(io.MultiWriter(f, h), asset.FileSize,
		"pulling "+path.Base(asset.Path),
		p.progressEvery(), p.stallAfter(), p.progressTo(), dlCancel)

	body := &readErrRecorder{r: resp.Body}
	n, err := io.Copy(pw, body)
	pw.Close()
	if err != nil {
		// A stall and an ordinary cancellation both surface as "context
		// canceled" out of io.Copy. Only one of them is a fact about the
		// transfer, so it is named rather than left to be guessed at.
		if pw.FiredStall() {
			return n, digest{}, &errStalled{
				label: "download of " + asset.Path,
				moved: pw.Moved(), total: asset.FileSize,
				idle:   p.stallAfter(),
				source: "the server stopped sending. Check the network path, or raise -StallTimeout.",
			}
		}
		if body.err != nil && ctx.Err() == nil {
			return n, digest{}, &errBodyCut{err: body.err}
		}
		return n, digest{}, fmt.Errorf("writing %s: %w", dest, err)
	}
	if err := f.Sync(); err != nil {
		return n, digest{}, fmt.Errorf("flushing %s: %w", dest, err)
	}
	if err := f.Close(); err != nil {
		return n, digest{}, fmt.Errorf("closing %s: %w", dest, err)
	}
	return n, h.digest(), nil
}

// orNA keeps an absent checksum visible in a log. A blank value is
// indistinguishable from a field that was never written.
func orNA(s string) string {
	if s == "" {
		return "NA"
	}
	return s
}

// fileModTime is the file's mtime, formatted like the Nexus timestamps so the
// two columns can be compared at a glance. Missing files return empty, which
// the table shows as NA - the honest answer for a file that is not there yet.
func fileModTime(path string) string {
	fi, err := os.Stat(path)
	if err != nil {
		return ""
	}
	// Same shape as the Nexus timestamps after the table shortens them. Two
	// date columns are only comparable if they format the same way: a local
	// time carrying seconds got truncated with a marker and read as an error
	// sitting next to a clean remote one.
	return fi.ModTime().Format("2006-01-02 15:04")
}

// unverifiedVerdict is the outcome when Nexus offered no checksum.
type unverifiedVerdict struct {
	failed bool
	reason string
}

// describeUnverified decides what to do with a download the server gave no
// checksum for.
//
// Separate from Pull so the truncation case is testable without a server, which
// is the case that matters: a dropped connection on a large file is the failure
// that actually happens, and it used to be published as a complete artifact.
func describeUnverified(reportedSize, written int64) unverifiedVerdict {
	switch {
	case reportedSize <= 0:
		// Nothing at all to check against. Accepted, and said plainly.
		return unverifiedVerdict{
			reason: "no checksum or size from Nexus, written but not verified"}
	case written != reportedSize:
		return unverifiedVerdict{failed: true, reason: fmt.Sprintf(
			"size mismatch: nexus %d bytes, got %d (no checksum was offered)",
			reportedSize, written)}
	default:
		// Size is not content. Say so, so nobody reads this as verified.
		return unverifiedVerdict{
			reason: "no checksum from Nexus, size matched but content unverified"}
	}
}

// sameHost reports whether a URL points at the same host as the API.
//
// # WHY THE DOWNLOAD URL IS CHECKED BEFORE CREDENTIALS ARE ATTACHED
//
// asset.DownloadURL is whatever the search API put in its JSON. Nothing
// guaranteed it was the same host, or even https. A compromised Nexus, a
// rewriting proxy, or a server with a misconfigured baseUrl could return
//
//	"downloadUrl": "http://collector/x"
//
// and the next pull handed over the Nexus service-account password in
// cleartext. Go strips Authorization across a redirect, so redirects were
// already covered - but this is the FIRST request, so nothing stripped it.
//
// A mismatch does not fail the download. It withholds the credential and says
// so loudly: a legitimately proxied Nexus keeps working for anonymous content,
// and anything that actually needed the credential fails with a 401 that names
// the reason, rather than succeeding at the cost of the password.
// sameHost delegates to nexus.SameHost.
//
// Kept as a one-line wrapper rather than replacing every call site: the name
// reads better here, and the comment above it explains WHY this check exists
// on the pull path. The implementation lives once, in the package that owns
// the client.
func sameHost(apiBase, other string) bool {
	return nexus.SameHost(apiBase, other)
}

// hostOf renders scheme://host for a message, without the path - which can
// carry the asset name and does not help identify the server.
func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "(unparseable)"
	}
	return u.Scheme + "://" + u.Host
}
