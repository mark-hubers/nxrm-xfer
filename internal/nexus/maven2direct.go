package nexus

// Direct, path-based access for maven2 repositories - because on maven2 the
// SEARCH API is the wrong tool, measured on the real server 2026-09-03:
//
//   - `group` is the MAVEN groupId, not the directory path. A path-shaped
//     group filter matches nothing, ever, so the narrowed listing found
//     zero and fell back to walking the ENTIRE repository - minutes of
//     paging on a big repo, for an answer that was one request away.
//   - files pushed with curl (or any plain PUT) carry NO coordinates at
//     all: `"maven2": {}` on every asset in the measured repo. No search
//     spelling - name=, group=, q= - can ever find them. They are
//     invisible to search BY DATA, not by index lag.
//
// What DOES work, both measured live:
//
//   - the CONTENT endpoint: /repository/<repo>/<path>. A HEAD answers with
//     Content-Length, Last-Modified, and an ETag that is the content's
//     MD5 or SHA1 - a real server-side checksum, so skip and verify stay
//     honest.
//     404 here is authoritative: the content endpoint IS the repository.
//   - the BROWSE endpoint: /service/rest/repository/browse/<repo>/<path>/
//     serves a directory listing scoped to exactly that path. One GET per
//     directory, no walking anything the caller did not ask about.
//
// THE FULL-REPOSITORY WALK NEVER RUNS FOR MAVEN2. It is provably useless
// for coordinate-less assets and lethal on a large repository; when the
// direct paths cannot answer, the honest move is an error, not a scan.

import (
	"context"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// formatCache remembers each repository's format so the per-command lookup
// is one request, not one per file. Guarded: workers share the client.
type formatCache struct {
	mu sync.Mutex
	m  map[string]string
}

// RepositoryFormat returns the repository's format ("raw", "maven2", ...),
// cached for the client's lifetime.
func (c *Client) RepositoryFormat(ctx context.Context, repository string) (string, error) {
	c.formats.mu.Lock()
	if c.formats.m == nil {
		c.formats.m = map[string]string{}
	}
	if f, ok := c.formats.m[repository]; ok {
		c.formats.mu.Unlock()
		return f, nil
	}
	c.formats.mu.Unlock()

	repo, err := c.GetRepository(ctx, repository)
	if err != nil {
		return "", err
	}
	c.formats.mu.Lock()
	c.formats.m[repository] = repo.Format
	c.formats.mu.Unlock()
	return repo.Format, nil
}

// contentURL is the direct download/HEAD address of one asset. The path is
// percent-escaped per segment - a file named "my file.zip" is a legal
// asset, and an unescaped space breaks request parsing outright.
func (c *Client) contentURL(repository, assetPath string) string {
	return c.base() + "/repository/" + url.PathEscape(repository) + escapePathSegments(NormaliseAssetPath(assetPath))
}

// escapePathSegments percent-escapes each /-separated segment, keeping the
// slashes as structure.
func escapePathSegments(p string) string {
	segs := strings.Split(p, "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	return strings.Join(segs, "/")
}

// StatAsset asks the content endpoint about exactly one path. nil,nil means
// authoritatively not there - unlike search, there is no index to lag.
func (c *Client) StatAsset(ctx context.Context, repository, assetPath string) (*Asset, error) {
	want := NormaliseAssetPath(assetPath)
	u := c.contentURL(repository, want)
	resp, err := c.do(ctx, http.MethodHead, u)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if c.Debug != nil {
		c.Debug.HTTP(http.MethodHead, u, resp.StatusCode, "")
	}
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return nil, nil
	case resp.StatusCode != http.StatusOK:
		return nil, Classify(resp.StatusCode, "HEAD %s: HTTP %d", u, resp.StatusCode)
	}

	a := &Asset{
		Path:        want,
		Repository:  repository,
		DownloadURL: u,
	}
	if n, err := strconv.ParseInt(resp.Header.Get("Content-Length"), 10, 64); err == nil {
		a.FileSize = n
	}
	// The header is an HTTP date. Stored as RFC 3339, the shape every search
	// and assets answer uses, so the table can show it in local time and
	// -Json gives one format whatever route found the file.
	a.LastModified = resp.Header.Get("Last-Modified")
	if t, err := http.ParseTime(a.LastModified); err == nil {
		a.LastModified = t.UTC().Format(time.RFC3339)
	}
	// Nexus's ETag on content is a digest of the bytes, quoted: the MD5 on
	// 3.97.2 (measured 2026-12-09), the SHA1 on the versions before it.
	// Taken only when it has exactly one of those shapes - an ETag is
	// allowed to be anything, and a wrong guess here would fail verifies
	// forever.
	switch etag := strings.Trim(strings.TrimPrefix(resp.Header.Get("Etag"), "W/"), `"`); {
	case isHex(etag, 40):
		a.Checksum.SHA1 = strings.ToLower(etag)
	case isHex(etag, 32):
		a.Checksum.MD5 = strings.ToLower(etag)
	}
	return a, nil
}

func isHex(s string, length int) bool {
	if len(s) != length {
		return false
	}
	for _, r := range s {
		if !strings.ContainsRune("0123456789abcdefABCDEF", r) {
			return false
		}
	}
	return true
}

// browseHref matches the listing's anchor tags. The rows have exactly two
// shapes, measured: a RELATIVE href ending "/" is a subdirectory, an
// ABSOLUTE href into /repository/ is a file.
var browseHref = regexp.MustCompile(`<a href="([^"]+)"`)

// maxBrowseDirs bounds the crawl. A directory tree that big under one
// prefix is a mistake being made quickly; stopping with an error beats
// hammering the server.
const maxBrowseDirs = 5000

// BrowseAssetsUnder lists every file below prefix by crawling the browse
// endpoint - one GET per directory, scoped to the asked-for path, nothing
// else touched. Each file is then HEADed for size and checksum, so skip
// and verify work exactly as they do everywhere else; that is one cheap
// request per file against the transfer it may save.
func (c *Client) BrowseAssetsUnder(ctx context.Context, repository, prefix string) ([]Asset, error) {
	root := strings.TrimRight(NormaliseAssetPath(prefix), "/")
	var files []string
	dirs := []string{root}
	seen := map[string]bool{root: true}
	visited := 0

	for len(dirs) > 0 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		dir := dirs[0]
		dirs = dirs[1:]
		visited++
		if visited > maxBrowseDirs {
			return nil, fmt.Errorf("more than %d directories under %s - refusing to crawl further", maxBrowseDirs, root)
		}

		u := c.base() + "/service/rest/repository/browse/" + url.PathEscape(repository) + escapePathSegments(dir) + "/"
		resp, err := c.doAccept(ctx, http.MethodGet, u, "text/html")
		if err != nil {
			return nil, err
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 8<<20+1))
		_ = resp.Body.Close()
		if c.Debug != nil {
			c.Debug.HTTP(http.MethodGet, u, resp.StatusCode, "("+strconv.Itoa(len(body))+" bytes of listing)")
		}
		if resp.StatusCode == http.StatusNotFound {
			if dir == root {
				return nil, nil // the prefix itself does not exist - a plain answer
			}
			continue // a directory vanished mid-crawl; the rest still counts
		}
		if resp.StatusCode != http.StatusOK {
			return nil, Classify(resp.StatusCode, "browsing %s: HTTP %d", u, resp.StatusCode)
		}
		if readErr != nil {
			return nil, fmt.Errorf("reading the listing for %s: %w", dir, readErr)
		}
		if len(body) > 8<<20 {
			// Parsing a TRUNCATED listing as if complete silently loses
			// every entry after the cut - a review probe put the only file
			// link past the limit and got an empty success. Too big is an
			// answer the caller must hear.
			return nil, fmt.Errorf("the listing for %s exceeds 8 MiB - refusing to parse a truncated page", dir)
		}

		for _, m := range browseHref.FindAllStringSubmatch(string(body), -1) {
			// The page is HTML, so the href arrives entity-encoded and may
			// be percent-encoded on top: a file named foo&bar.jar appears
			// as foo&amp;bar.jar, a space as %20. String-slicing the raw
			// text silently drops or mangles those - a review probe lost a
			// file to each spelling - so every href is DECODED like a
			// browser would: entities first, then parsed as a URL, whose
			// Path comes back percent-decoded.
			href := html.UnescapeString(m[1])
			switch {
			case href == "../" || strings.HasPrefix(href, ".."):
				// the Parent Directory row
			case strings.Contains(href, "://"):
				// A file: an absolute URL into /repository/<repo>/<path>.
				u, err := url.Parse(href)
				if err != nil {
					continue // not a parseable link - not ours
				}
				marker := "/repository/" + repository + "/"
				i := strings.Index(u.Path, marker)
				if i < 0 {
					continue // a link to somewhere else entirely - not ours
				}
				path := NormaliseAssetPath(u.Path[i+len(marker):])
				// THE CRAWL CANNOT ESCAPE ITS ROOT. A listing is server
				// content; a hostile or simply odd page could link to a
				// same-repo path OUTSIDE the asked-for tree, and a review
				// probe did exactly that. Everything returned must live
				// under the prefix the caller named.
				if path != root && !strings.HasPrefix(path, root+"/") {
					continue
				}
				files = append(files, path)
			case strings.HasSuffix(href, "/"):
				seg := strings.TrimSuffix(href, "/")
				if unesc, err := url.PathUnescape(seg); err == nil {
					seg = unesc
				}
				// "." is this directory linking to itself - queuing it
				// grows a /x/./././ chain until the crawl cap. Measured by
				// a review probe: a page holding only <a href="./"> ran to
				// the 5000-directory refusal instead of terminating. A
				// decoded segment carrying a slash cannot be one real
				// directory name either.
				if seg == "" || seg == "." || strings.Contains(seg, "/") ||
					strings.HasPrefix(seg, "?") || strings.HasPrefix(seg, "#") {
					continue
				}
				sub := dir + "/" + seg
				if !seen[sub] {
					seen[sub] = true
					dirs = append(dirs, sub)
				}
			}
		}
	}
	// The per-file HEADs run CONCURRENTLY, bounded. Serially, a real
	// nightly tree took 7m26s through a tunnel - thousands of round trips
	// one at a time. Eight at once is polite to the server and turns the
	// wait into the network's actual latency, not its latency times the
	// file count.
	out := make([]Asset, len(files))
	present := make([]bool, len(files))
	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup
	var firstErr error
	var errMu sync.Mutex
	for i, path := range files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(i int, path string) {
			defer wg.Done()
			defer func() { <-sem }()
			a, err := c.StatAsset(ctx, repository, path)
			if err != nil {
				errMu.Lock()
				if firstErr == nil {
					firstErr = fmt.Errorf("stat %s: %w", path, err)
				}
				errMu.Unlock()
				return
			}
			if a != nil {
				out[i] = *a
				present[i] = true
			}
		}(i, path)
	}
	wg.Wait()
	if firstErr != nil {
		return nil, firstErr
	}
	final := out[:0]
	for i := range out {
		if present[i] {
			final = append(final, out[i])
		}
	}
	c.Debug.D1(1, "browse crawl under %s: %d directories, %d files", root, visited, len(final))
	return final, nil
}
