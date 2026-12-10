package xfer

// Local hashing, in one place, computing all three algorithms in one read.
//
// The server decides which checksums an asset carries - sha256 on raw,
// sometimes only md5 elsewhere - and which one it will carry is not known
// until the asset is looked at. Hashing the local file twice would double
// the IO on exactly the large files where it hurts, and choosing one
// algorithm up front reintroduces the ordering problem everywhere. So one
// pass feeds both hashers, and match() picks the strongest comparison the
// server's side allows.

import (
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"fmt"
	"hash"
	"io"
	"os"
	"strings"

	"github.com/mark-hubers/nxrm-xfer/internal/nexus"
)

// digest carries both fingerprints of one byte stream.
type digest struct {
	MD5    string
	SHA1   string
	SHA256 string
}

// forAlgo returns the digest's value for a nexus.Checksum algorithm name.
func (d digest) forAlgo(algo string) string {
	switch algo {
	case "sha256":
		return d.SHA256
	case "sha1":
		return d.SHA1
	case "md5":
		return d.MD5
	default:
		return ""
	}
}

// digestWriter feeds both hashers from one stream.
type digestWriter struct {
	md5h, sha1h, sha256h hash.Hash
}

func newDigestWriter() *digestWriter {
	// sha1 joined md5 and sha256 when maven2 direct access arrived: on a
	// coordinate-less maven2 asset the ONLY server checksum is the ETag,
	// which Nexus computes as the content's sha1. Same single read.
	return &digestWriter{md5h: md5.New(), sha1h: sha1.New(), sha256h: sha256.New()}
}

func (w *digestWriter) Write(p []byte) (int, error) {
	// Hash writes never fail; the MultiWriter contract still applies.
	if n, err := w.md5h.Write(p); err != nil {
		return n, err
	}
	if n, err := w.sha1h.Write(p); err != nil {
		return n, err
	}
	return w.sha256h.Write(p)
}

func (w *digestWriter) digest() digest {
	return digest{
		MD5:    fmt.Sprintf("%x", w.md5h.Sum(nil)),
		SHA1:   fmt.Sprintf("%x", w.sha1h.Sum(nil)),
		SHA256: fmt.Sprintf("%x", w.sha256h.Sum(nil)),
	}
}

// digestFile hashes a local file once, both algorithms. A missing file is
// an empty digest and no error - same contract the old FileMD5 had, because
// "not there yet" is an ordinary pull state, not a fault.
func digestFile(path string) (digest, error) {
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return digest{}, nil
	}
	if err != nil {
		return digest{}, err
	}
	defer func() { _ = f.Close() }()
	w := newDigestWriter()
	if _, err := io.Copy(w, f); err != nil {
		return digest{}, fmt.Errorf("hashing %s: %w", path, err)
	}
	return w.digest(), nil
}

// match compares a local digest against the checksums the server offered,
// on the strongest algorithm both sides share. ok=false with algo="" means
// the server offered nothing to compare - the caller falls back to size.
func match(c nexus.Checksum, d digest) (ok bool, algo, want, got string) {
	algo, want = c.Best()
	if algo == "" {
		return false, "", "", ""
	}
	got = d.forAlgo(algo)
	return got != "" && strings.EqualFold(got, want), algo, want, got
}
