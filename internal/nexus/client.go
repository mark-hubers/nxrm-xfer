// Package nexus is a small client for the Nexus Repository Manager REST API.
//
// Only the parts this tool needs: find an asset, read its checksum, upload a
// component, download an asset. No dependencies outside the standard library,
// so the binary is auditable and builds offline.
//
// The design carries lessons that cost real debugging in the PowerShell
// original. They are encoded here rather than left to be rediscovered:
//
//   - An asset name is the STORED PATH and begins with a slash. Queried without
//     it, the search matches nothing and returns no error, which is
//     indistinguishable from the asset not existing.
//
//   - The exact-name search does not answer for every format. It returns one
//     item for a raw asset and NOTHING for a yum OR a maven2 asset given the
//     same stored path - measured live 2026-09-01 against a real maven2
//     repository (name=<full path> returned zero items where a raw asset with
//     an equivalent path returns one). A fallback is required, not optional,
//     and it is paid on EVERY maven2 and yum lookup, not just an occasional one.
//
//   - The q= fallback is FUZZY and PAGED. It tokenises on punctuation, so it
//     never matches a filename as one string, and it returns a
//     continuationToken. Both mean the caller must match the path itself and
//     must follow the pages. On a real maven2 repository this pagination can
//     run long enough to matter - measured 2026-09-01, a single-file lookup
//     did not return within 2 minutes. See findAssetByQuery's summary log line
//     for how to see the page count without guessing.
package nexus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/mark-hubers/nxrm-xfer/internal/dbg"
	"github.com/mark-hubers/nxrm-xfer/internal/retry"
)

// Checksum holds the digests Nexus reports for an asset.
//
// Not every format carries every field: maven2 assets have md5 and sha1 only,
// while raw assets also have sha256 and sha512. Comparisons prefer the
// strongest algorithm the server offered - sha256 when present, md5 as the
// fallback that is present everywhere. See Best.
type Checksum struct {
	MD5    string `json:"md5"`
	SHA1   string `json:"sha1"`
	SHA256 string `json:"sha256"`
	SHA512 string `json:"sha512"`
}

// Best returns the strongest checksum this asset carries that the tool
// also computes locally: sha256 when the server offers it, else md5, else
// nothing. MD5 collisions can be manufactured; sha256's cannot, which is
// what makes the skip-and-verify decisions supply-chain grade wherever
// the server cooperates. Preferring the strong one when both are present
// is deliberate: if the two ever disagree, sha256 is the one to believe.
func (c Checksum) Best() (algo, value string) {
	if c.SHA256 != "" {
		return "sha256", c.SHA256
	}
	// sha1 sits between: weaker than sha256, stronger than md5 - and on a
	// coordinate-less maven2 asset it is the only checksum the server has
	// (the content ETag). Preferring it over md5 costs nothing.
	if c.SHA1 != "" {
		return "sha1", c.SHA1
	}
	if c.MD5 != "" {
		return "md5", c.MD5
	}
	return "", ""
}

// Asset is one stored file.
type Asset struct {
	ID           string   `json:"id"`
	Path         string   `json:"path"`
	DownloadURL  string   `json:"downloadUrl"`
	Repository   string   `json:"repository"`
	Format       string   `json:"format"`
	FileSize     int64    `json:"fileSize"`
	LastModified string   `json:"lastModified"`
	Checksum     Checksum `json:"checksum"`
}

// Repository is the subset of repository detail this tool reads.
type Repository struct {
	Name   string `json:"name"`
	Format string `json:"format"`
	Type   string `json:"type"`
	URL    string `json:"url"`
}

type assetSearchResult struct {
	Items             []Asset `json:"items"`
	ContinuationToken string  `json:"continuationToken"`
}

// Client talks to one Nexus server.
//
// Username and Password may both be empty, which means anonymous. Anonymous has
// to be chosen by the caller rather than inferred from a missing password
// elsewhere: falling back silently would turn a broken credential into a quiet
// downgrade that proves nothing about the account it was meant to use.
type Client struct {
	// BaseURL is the base as CONFIGURED. Use Base() to get the one in effect:
	// a context-path correction replaces it at runtime, and reading this field
	// after that point silently ignores the correction.
	//
	// Only compare hostnames with this. The upload path built its URL from it
	// and posted every file to the uncorrected base.
	BaseURL  string // e.g. https://host/nexus
	Username string
	Password string
	HTTP     *http.Client

	// UserAgent is sent on every request bound for this server. It is the
	// only part of a request that can say WHY a transfer is happening, and
	// Nexus logs it verbatim. Applied by the Transport, so a new call site
	// cannot forget it; changing it after New() takes effect.
	UserAgent string

	// Server is the Server header from the first response, when the server
	// discloses one: "Nexus/3.83.1 (PRO)". Empty until then.
	Server string

	// CertWarnDays warns through Warn when the served TLS certificate expires
	// within this many days. 0 disables. A client that runs thousands of
	// times a day is a certificate monitor with an audience.
	CertWarnDays int

	// Warn receives one-line warnings. nil is silent.
	Warn func(string)

	firstOnce sync.Once

	// Debug is optional. A nil writer is silent, so callers that do not care
	// need not construct one.
	Debug *dbg.Writer

	// Retry governs transient failures. The zero value does not retry, which
	// keeps every existing test deterministic without opting out of anything.
	Retry retry.Policy

	// formats caches each repository's format for the client's lifetime, so
	// the maven2-vs-everything-else routing costs one request per command,
	// not one per file. Its own mutex: workers share the client.
	formats formatCache

	// resolvedBase is the base URL after a context-path correction, and
	// baseTried records that the correction was attempted. See baseurl.go.
	//
	// Guarded because a correction can replace the base while transfers are
	// running. Read them through base(), never directly.
	baseMu       sync.RWMutex
	resolvedBase string
	baseTried    bool

	// baseDone is closed when the one probe finishes, however it ends. Callers
	// that arrive while it is in flight wait on it and then use its answer,
	// instead of accepting their own 404 as final - which under -Concurrency
	// failed every worker but one. See resolveContextPath.
	baseDone chan struct{}
}

// ConnectTimeout bounds opening a connection: the TCP dial, to Nexus or to
// the proxy. A working connect takes well under a second even over a VPN, so
// this only ever ends a dial that was not going to succeed.
const ConnectTimeout = 10 * time.Second

// New builds a client. Pass empty username and password for anonymous access.
func New(baseURL, username, password string) *Client {
	c := &Client{
		UserAgent: DefaultUserAgent,
		// Normalised, not just trimmed: people paste the address out of the
		// browser or the API docs, and both carry things a base URL cannot
		// contain. See NormaliseBaseURL.
		BaseURL:  NormaliseBaseURL(baseURL),
		Username: username,
		Password: password,
		// NO Timeout HERE, DELIBERATELY, and this is a correctness fix.
		//
		// http.Client.Timeout is a deadline on the WHOLE request, body
		// included. At five minutes it could not tell a healthy twelve-minute
		// upload of a 4 GB artifact from a socket that died in the first
		// second: both were killed at exactly five minutes. For a tool whose
		// stated job is large artifacts over a VPN, the safety net was cutting
		// the rope.
		//
		// What replaces it is narrower and does not punish size:
		//   ResponseHeaderTimeout  the server has 60s to START answering,
		//                          which catches a dead endpoint fast
		//   xfer's stall detector  ends a transfer whose BYTES stop moving,
		//                          however long it has been running
		//
		// A slow transfer is now slow. Only a stopped one is a failure.
		HTTP: &http.Client{
			Transport: &http.Transport{
				// ProxyFromEnvironment by default. SetProxy replaces this
				// when a tool-specific proxy is configured.
				//
				// THIS LINE IS LOAD-BEARING AND EASY TO LOSE. http.DefaultTransport
				// already has it, but supplying a CUSTOM Transport replaces the
				// default entirely and Proxy then defaults to nil - so proxy
				// support would vanish silently the next time somebody adds a
				// timeout here. Stated explicitly for that reason.
				Proxy: http.ProxyFromEnvironment,
				// The same trap as Proxy, and it was sprung: the default
				// Transport dials with a 30s limit, a custom one with none,
				// so a host that drops packets waited out the OS connect
				// timeout - 75s on macOS, measured - every attempt, and
				// -SelfUpdate sat silent for over six minutes. Through a
				// proxy this dial is to the proxy.
				DialContext: (&net.Dialer{
					Timeout:   ConnectTimeout,
					KeepAlive: 30 * time.Second,
				}).DialContext,
				ResponseHeaderTimeout: 60 * time.Second,
				TLSHandshakeTimeout:   20 * time.Second,
				ExpectContinueTimeout: 5 * time.Second,
				ForceAttemptHTTP2:     true,
				MaxIdleConns:          32,
				IdleConnTimeout:       90 * time.Second,
			},
		},
	}

	// Wrapping the Transport rather than editing the six places that build
	// requests: a wrapper cannot be forgotten by the seventh. The closures
	// are read at request time, because both the User-Agent and the base URL
	// are set after New().
	c.HTTP.Transport = &transport{
		base:    c.HTTP.Transport,
		ua:      func() string { return c.UserAgent },
		apiBase: c.base,
		first:   c.observeFirst,
	}
	return c
}

// observeFirst reads what the server discloses about itself off the first
// response: the Server header, and the certificate it is actually serving.
//
// The certificate check is the stale-deploy case - the CA renewed, nobody
// installed it - which a scheduled check with no audience once missed for
// sixteen days. Every run of this tool has an audience.
func (c *Client) observeFirst(req *http.Request, resp *http.Response) {
	c.firstOnce.Do(func() {
		c.Server = resp.Header.Get("Server")
		if c.Warn == nil || c.CertWarnDays <= 0 || resp.TLS == nil ||
			len(resp.TLS.PeerCertificates) == 0 {
			return
		}
		notAfter := resp.TLS.PeerCertificates[0].NotAfter
		left := time.Until(notAfter)
		if left > time.Duration(c.CertWarnDays)*24*time.Hour {
			return
		}
		host := req.URL.Hostname()
		when := notAfter.UTC().Format("2006-01-02")
		if left < 0 {
			c.Warn(fmt.Sprintf("-WARNING- the TLS certificate for %s EXPIRED on %s", host, when))
			return
		}
		c.Warn(fmt.Sprintf("-WARNING- the TLS certificate for %s expires in %d days (%s). Renew it before then.",
			host, int(left.Hours()/24), when))
	})
}

// Anonymous reports whether this client will send no credentials.
func (c *Client) Anonymous() bool { return c.Username == "" && c.Password == "" }

func (c *Client) do(ctx context.Context, method, u string) (*http.Response, error) {
	return c.doAccept(ctx, method, u, "application/json")
}

// doAccept is do() with the Accept type spelled out. The API speaks JSON;
// the repository BROWSE endpoint speaks HTML and answers 406 to a
// JSON-only Accept - measured live on the first maven2 crawl.
func (c *Client) doAccept(ctx context.Context, method, u, accept string) (*http.Response, error) {
	// A FRESH request per attempt, which is the retry package's documented
	// contract: "the caller passes a function that builds a fresh request each
	// time... that is why this takes a constructor and not a *http.Request".
	//
	// Reusing one request works for a bodyless GET and breaks silently the day
	// this grows a body, because a consumed body cannot be re-read. Following
	// the contract now costs nothing and removes a trap.
	resp, err := retry.Do(ctx, c.Retry, c.Debug, method+" "+u, func() (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, method, u, nil)
		if err != nil {
			// LOCAL. A request that cannot be built will not build on the
			// second attempt either, so retrying it only delays the same error
			// by the length of the schedule. The upload path already knew this;
			// the fix was not carried across until now.
			return nil, retry.Fatal(err)
		}
		req.Header.Set("Accept", accept)
		if !c.Anonymous() {
			req.SetBasicAuth(c.Username, c.Password)
		}
		return c.HTTP.Do(req)
	})
	if err != nil || resp.StatusCode != http.StatusNotFound {
		return resp, err
	}

	// A 404 on the FIRST request is far more often a wrong context path than a
	// missing artifact, and the two are indistinguishable from the status code
	// alone. resolveContextPath settles it by asking the other path, once.
	retryURL, ok := c.resolveContextPath(ctx, u)
	if !ok {
		return resp, nil
	}
	resp.Body.Close()
	return c.doAccept(ctx, method, retryURL, accept)
}

// ErrUnauthorised marks a 401 or 403 from the server.
//
// Exit 3 is documented as "no credential, or Nexus rejected it", but a
// rejection DURING a transfer used to surface as a plain error and exit 1 -
// only secret resolution and whoami produced 3. A caller cannot tell a bad
// password from a broken server, which are fixed by different people.
var ErrUnauthorised = errors.New("the server rejected the credential")

// Classify turns an HTTP status into an error that carries its own meaning.
//
// EVERY non-2xx in this package and in xfer goes through it. It used to be
// applied on two request paths out of eleven, so a wrong password on a push
// failed at GetRepository - the first call the command makes - and exited 1,
// "something unexpected", instead of 3, "Nexus rejected it". Those two get
// fixed by different people.
func Classify(status int, format string, args ...any) error {
	base := fmt.Errorf(format, args...)
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return fmt.Errorf("%w: %w", ErrUnauthorised, base)
	}
	return base
}

// ClassifyBody is Classify for the sites that hold the response body too.
//
// Nexus does not always put an authorization refusal on a 401 or 403. Its
// content-selector and privilege refusals ride on a 400:
//
//	HTTP 400 [{"id":"*","message":"Not authorized for requested path '...'"}]
//
// Found live, 2026-08-24, pushing anonymously at a repo that requires a login:
// the run exited 1, "something unexpected", while the server was saying "not
// authorized" in as many words. The match is deliberately the literal phrase
// and nothing broader - any message containing it IS an authorization answer,
// whatever status it rode in on, and a genuine bad-request never says it.
func ClassifyBody(status int, body, format string, args ...any) error {
	base := Classify(status, format, args...)
	if errors.Is(base, ErrUnauthorised) {
		return base
	}
	if strings.Contains(body, "Not authorized") {
		return fmt.Errorf("%w: %w", ErrUnauthorised, base)
	}
	return base
}

func (c *Client) getJSON(ctx context.Context, u string, out any) (int, error) {
	resp, err := c.do(ctx, http.MethodGet, u)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()

	// BOUNDED. This was an unbounded io.ReadAll, and it is the one place in
	// the tool where a response is read whole into memory.
	//
	// Every JSON answer here is one page of a listing - a repository record, a
	// page of search results - measured in kilobytes. But "measured in
	// kilobytes" is a statement about a well-behaved server, and this runs on
	// build machines with far less memory than the artifacts it moves. A
	// server that streamed gigabytes of JSON, through a fault or a misrouted
	// URL, would take the process with it.
	//
	// 32 MB is absurd for a page and cheap to refuse. The artifact paths never
	// come through here: they stream, which is why a 4 GB transfer costs tens
	// of megabytes rather than four gigabytes.
	const maxJSONBody = 32 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxJSONBody+1))
	if err != nil {
		return resp.StatusCode, err
	}
	if len(body) > maxJSONBody {
		return resp.StatusCode, fmt.Errorf(
			"%s answered with more than %d MB of JSON. That is not a page of "+
				"results; check the URL is a Nexus API endpoint", u, maxJSONBody>>20)
	}
	c.Debug.HTTP(http.MethodGet, u, resp.StatusCode, string(body))

	if resp.StatusCode != http.StatusOK {
		return resp.StatusCode, nil
	}
	if out != nil {
		if err := json.Unmarshal(body, out); err != nil {
			return resp.StatusCode, fmt.Errorf("decoding response from %s: %w", u, err)
		}
	}
	return resp.StatusCode, nil
}

// searchURL builds a search URL from structured parameters.
//
// Deliberately not string concatenation. The original PowerShell built this by
// hand and shipped name=%22<path>%22 - quoted, and missing the leading slash -
// which matched nothing on every call. url.Values encodes once, correctly, and
// makes that shape hard to write.
func (c *Client) searchURL(endpoint string, params map[string]string) string {
	v := url.Values{}
	for k, val := range params {
		if val != "" {
			v.Set(k, val)
		}
	}
	return fmt.Sprintf("%s/service/rest/v1/%s?%s", c.base(), endpoint, v.Encode())
}

// NormaliseAssetPath returns the path in the form Nexus stores and matches:
// exactly one leading slash, forward separators.
//
// Callers pass paths from all directions - user input, a local walk on Windows,
// a value read back from the API that already has a slash. Normalising in one
// place means neither a missing slash nor a doubled one can reach the server.
// A doubled slash is not a near miss: Nexus answers // with a validation error
// body, and the PowerShell wrote that error to disk as if it were the artifact.
func NormaliseAssetPath(p string) string {
	p = strings.ReplaceAll(p, "\\", "/")
	// Collapse EVERY run of slashes, not just the leading one. ReplaceAll is
	// single-pass, so one call turns /// into // and stops - the loop runs
	// until nothing is left to collapse. Found by fuzzing: without it the
	// doc's own claim ("a doubled slash cannot reach the server") was false
	// for doubled slashes in the middle of a path.
	for strings.Contains(p, "//") {
		p = strings.ReplaceAll(p, "//", "/")
	}
	return "/" + strings.TrimLeft(p, "/")
}

// FindAsset returns the asset stored at exactly assetPath, or nil if there is
// none. A nil result with a nil error means "not there", which is a normal
// answer and not a failure.
//
// Two stages, because one is not enough:
//
//  1. exact name search - works for raw and maven2
//  2. q= fallback, paged - needed for yum, where stage one returns nothing
//     even given the stored path verbatim
//
// Both stages confirm the path here rather than trusting the server to have
// found the right thing, because q= is fuzzy.
func (c *Client) FindAsset(ctx context.Context, repository, assetPath string) (*Asset, error) {
	want := NormaliseAssetPath(assetPath)
	c.Debug.Transform("AssetPath", assetPath, want)

	// maven2 goes DIRECT and never touches search: its assets can carry no
	// coordinates at all (curl-pushed files, measured live: "maven2": {}),
	// which makes them invisible to every search spelling - and the content
	// endpoint answers authoritatively in one HEAD. See maven2direct.go.
	if f, ferr := c.RepositoryFormat(ctx, repository); ferr != nil {
		// Except when nothing could connect at all, or the run was stopped:
		// the search would then spend a second full retry budget reaching
		// the same unreachable server. -SelfUpdate did exactly that.
		if _, down := retry.NoConnection(ferr); down || ctx.Err() != nil {
			return nil, ferr
		}
		// The format could not be learned - said out loud, then the search
		// chain proceeds. This is survivable now BECAUSE of the both-ways
		// work: the browse crawl rescues listings and the content HEAD
		// rescues single files before any full walk, whatever the format.
		c.Debug.D1(1, "could not learn the repository format (%v); using the search chain", ferr)
	} else if f == "maven2" {
		c.Debug.D1(1, "maven2 repository: direct content HEAD, search skipped")
		return c.StatAsset(ctx, repository, want)
	}

	// Stage one: exact name.
	var res assetSearchResult
	u := c.searchURL("search/assets", map[string]string{"repository": repository, "name": want})
	status, err := c.getJSON(ctx, u, &res)
	if err != nil {
		return nil, err
	}
	// A non-200 is an ERROR, not an absence. Treating 401, 403 or 500 as "not
	// there" makes the caller conclude the file needs transferring - so a
	// permissions problem turns into a silent re-upload. Raised by review and
	// proved with a test before this was changed.
	if status != http.StatusOK {
		return nil, Classify(status, "searching %s for %s: HTTP %d", repository, want, status)
	}
	if a := matchPath(res.Items, want); a != nil {
		return a, nil
	}

	// Stage two: fuzzy, paged fallback.
	// Several different situations produce this, and saying only one of them
	// sends the reader chasing the wrong problem. Naming all of them is the
	// difference between a useful log line and a misleading one.
	c.Debug.D1(1, "exact name matched nothing, trying q= fallback "+
		"(normal for a new file, and for EVERY yum or maven2 asset - "+
		"neither format answers name= at all, see the package doc)")
	leaf := want[strings.LastIndex(want, "/")+1:]
	if leaf != "" {
		a, err := c.findAssetByQuery(ctx, repository, leaf, want)
		if err != nil {
			return nil, err
		}
		if a != nil {
			return a, nil
		}
	}

	// Stage three: ask the repository instead of the index.
	//
	// Both stages above read the SEARCH index, so both are wrong together when
	// the index is stale or empty - measured on a yum proxy repo whose index
	// returned nothing while the repository served 94 files. Without this, that
	// state makes find answer "not there, with authority" and push re-upload a
	// file that is already present. See assetsapi.go for why this is last and
	// not first.
	// A FAILED FALLBACK MUST NEVER BE WORSE THAN NO FALLBACK.
	//
	// Search already answered 200 with nothing, which is an authoritative "not
	// there". This is a second opinion, and when a second opinion cannot be
	// obtained the first one still stands. Making its failure fatal would give
	// a WORSE answer than before this existed to everyone on a Nexus without
	// the endpoint, or on an account that may search but not list assets:
	// find's exit 6 would become exit 1 for a file that is genuinely absent.
	//
	// Caught by ten existing tests when this error was returned instead.
	// The cheapest second opinion comes FIRST: one HEAD on the content
	// endpoint - the same call that answers maven2 authoritatively works on
	// every format (measured on raw: ETag carries the sha1 there too). Only
	// when the HEAD itself cannot run does the assets-API walk get its
	// turn, and only when THAT fails does search's "not there" stand.
	c.Debug.D1(1, "the search index has nothing; asking the content endpoint directly")
	if a, err := c.StatAsset(ctx, repository, want); err == nil && a != nil {
		return a, nil
	} else if err != nil {
		c.Debug.D1(1, "the content HEAD did not answer (%v); asking the assets API", err)
	}
	// A content-endpoint 404 here is NOT treated as the final word the way
	// it is on maven2: this chain exists for servers and accounts in odd
	// states, and the never-worse rule says every remaining door gets its
	// chance before search's "not there" stands.
	a, err := c.findAssetViaAssetsAPI(ctx, repository, want)
	if err != nil {
		c.Debug.D1(1, "the assets API fallback did not answer (%v); "+
			"keeping the search result, which was: not there", err)
		return nil, nil
	}
	return a, nil
}

// maxSearchPages caps the fallback. A malformed or repeating continuation token
// would otherwise loop forever, and no real repository needs this many pages to
// locate one filename.
const maxSearchPages = 50

// findAssetByQuery is the cost centre for maven2 and yum lookups - every one
// of them lands here, because name= never answers for either format (see the
// package doc). It logs a SUMMARY at -Debug1 regardless of outcome, not just
// per-page detail at -Debug2, because "how many pages did this actually take"
// is the question worth answering without turning on the noisier flag - it is
// exactly the number that tells a person or an AI reading the log whether a
// slow lookup is normal fallback cost or something actually wrong.
func (c *Client) findAssetByQuery(ctx context.Context, repository, query, wantPath string) (*Asset, error) {
	base := c.searchURL("search/assets", map[string]string{
		"repository": repository,
		"q":          query,
	})

	start := time.Now()
	var found *Asset
	page := 0
	err := c.paged(ctx, "searching "+repository+" for "+wantPath, base, maxSearchPages,
		func(pageURL string) (string, bool, error) {
			page++
			// Reset the whole struct: json.Unmarshal leaves ABSENT fields
			// untouched, so a token from an earlier page would survive.
			var res assetSearchResult

			status, err := c.getJSON(ctx, pageURL, &res)
			if err != nil {
				return "", false, err
			}
			if status != http.StatusOK {
				return "", false, Classify(status,
					"searching %s (page %d) for %s: HTTP %d",
					repository, page, wantPath, status)
			}
			c.Debug.D1(2, "q= page %d: %d item(s)", page, len(res.Items))

			if a := matchPath(res.Items, wantPath); a != nil {
				c.Debug.D1(2, "matched on page %d", page)
				found = a
				return "", true, nil
			}
			return res.ContinuationToken, false, nil
		})
	elapsed := time.Since(start).Round(10 * time.Millisecond)
	switch {
	case err != nil:
		c.Debug.D1(1, "q= fallback for %s: failed after %d page(s), %s (%v)",
			wantPath, page, elapsed, err)
	case found != nil:
		c.Debug.D1(1, "q= fallback for %s: found on page %d of %d checked, %s",
			wantPath, page, page, elapsed)
	default:
		c.Debug.D1(1, "q= fallback for %s: not found after %d page(s), %s%s",
			wantPath, page, elapsed, func() string {
				if page >= maxSearchPages {
					return " (hit the maxSearchPages cap - the assets-API fallback runs next)"
				}
				return ""
			}())
	}
	if err != nil {
		return nil, err
	}
	// nil with no error means walked to the end and it is not there, which is
	// the answer the caller wants rather than an error.
	return found, nil
}

// matchPath picks the asset whose path matches exactly.
//
// Exact, never a prefix or a contains. q= is fuzzy, and accepting a near match
// would skip a file that genuinely changed - far worse than transferring it
// again.
func matchPath(items []Asset, want string) *Asset {
	for i := range items {
		if items[i].Path == want {
			return &items[i]
		}
	}
	return nil
}

// GetRepository reads a repository's format and type, which decides how an
// upload must be shaped.
func (c *Client) GetRepository(ctx context.Context, name string) (*Repository, error) {
	var r Repository
	u := fmt.Sprintf("%s/service/rest/v1/repositories/%s", c.base(), url.PathEscape(name))
	status, err := c.getJSON(ctx, u, &r)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		// The FIRST request most commands make, so this is where a bad
		// credential usually surfaces.
		return nil, Classify(status, "repository %q: HTTP %d", name, status)
	}
	return &r, nil
}

// ListAssetsUnder returns every asset whose stored path is at or below prefix.
//
// There is no recursive folder endpoint in the Nexus API. The group= parameter
// looks like one and is not: it matches a folder EXACTLY, so asking for a
// directory that contains only subdirectories returns nothing. Measured
// Aug-22-2026 against the live server - group=/a/b returned 6 items while
// group=/a/b/c returned 0, because c holds only further folders.
//
// WHAT WAS MISSED THE FIRST TIME: group=<prefix>* (a trailing wildcard) IS a
// real server-side prefix filter, even though a bare group=<prefix> is not.
// Measured 2026-09-01 against nexus.example.com: a three-version subtree
// (21 assets) came back from a wildcard query where the bare exact-match form
// returned 0 for the same prefix. That is the fast path below.
//
// AND WHAT THAT MEASUREMENT HID, caught live 2026-09-02 within a day of
// shipping: the first form used was group=<prefix>/* - slash, then star -
// and an asset sitting DIRECTLY in the prefix folder has group exactly
// <prefix>, which <prefix>/* does not match. The 2026-09-01 test happened to
// use a parent folder whose files all sat in version subfolders, so the miss
// was invisible; a folder holding both a direct file and a subfolder
// (/examples/hello.txt + /examples/tree/...) returned the subtree WITHOUT
// the direct file, non-empty, so the full-walk fallback never fired - and
// pull -Recurse delivered a silently partial tree with exit 0. The fix is
// the form used below: group=<prefix>* with NO slash before the star, which
// matches the exact group (Lucene * spans zero characters) and every
// subfolder. Both forms measured against the live server, 4 of 4 versus
// 3 of 4 on the same fixture.
//
// The no-slash form can OVER-match a sibling (group=/lib* also matches
// /libexec), and that is safe by construction: the same client-side prefix
// check this function has always applied (listAssetsMatching) still runs on
// whatever the server hands back, so a sibling's assets are discarded there.
// An older Nexus that ignores the wildcard entirely still produces an empty
// narrowed answer, which is never trusted alone; it falls through to the
// full walk this function has always done, unchanged.
//
// WHAT THIS DOES NOT GUARD AGAINST, reviewed 2026-09-01 and found to be a
// PRE-EXISTING property of this function, not something the narrowed path
// introduces: both the narrowed query and the full walk read Nexus's SEARCH
// INDEX, not the repository's own records, and a non-empty answer from either
// one is trusted as complete. If that index is incompletely populated for a
// prefix - replication lag on a just-uploaded asset is the known cause
// elsewhere in this codebase, see listAssetsUnderViaAssetsAPI below - a
// PARTIAL non-empty result is indistinguishable here from a complete one, and
// the assets-API fallback never fires because it is gated on len(out) == 0,
// not on "was this complete". A caller such as pull -Recurse would then
// silently transfer fewer files than actually exist and report success. This
// was true of the pre-2026-09-01 full-walk code as well - it read the same
// index with the same all-or-nothing fallback gate - so this is not a new
// regression, but it is not fixed either. Closing it needs a way to tell
// "the index has nothing here" apart from "the index has less than reality
// here", which search results alone do not carry.
//
// A trailing slash is added to the prefix before matching so that a folder
// named "lib" cannot also match "libexec".
func (c *Client) ListAssetsUnder(ctx context.Context, repository, prefix string) ([]Asset, error) {
	want := NormaliseAssetPath(prefix)
	dirPrefix := strings.TrimRight(want, "/") + "/"

	// maven2 crawls the path-scoped BROWSE endpoint and NEVER walks the
	// repository: a path-shaped group filter can never match (group is the
	// maven groupId there), so the old chain always fell through to paging
	// every asset on the server - minutes on a big repository, measured
	// live 2026-09-03. See maven2direct.go for the whole story.
	if f, ferr := c.RepositoryFormat(ctx, repository); ferr != nil {
		// Except when nothing could connect at all, or the run was stopped:
		// the search would then spend a second full retry budget reaching
		// the same unreachable server. -SelfUpdate did exactly that.
		if _, down := retry.NoConnection(ferr); down || ctx.Err() != nil {
			return nil, ferr
		}
		// The format could not be learned - said out loud, then the search
		// chain proceeds. This is survivable now BECAUSE of the both-ways
		// work: the browse crawl rescues listings and the content HEAD
		// rescues single files before any full walk, whatever the format.
		c.Debug.D1(1, "could not learn the repository format (%v); using the search chain", ferr)
	} else if f == "maven2" {
		c.Debug.D1(1, "maven2 repository: browse-endpoint crawl, search and full walk skipped")
		return c.BrowseAssetsUnder(ctx, repository, want)
	}

	narrowed, err := c.listAssetsMatching(ctx, repository, "narrowed",
		map[string]string{"repository": repository,
			"group": strings.TrimRight(want, "/") + "*"},
		want, dirPrefix)
	if err != nil {
		return nil, err
	}
	if len(narrowed) > 0 {
		return narrowed, nil
	}
	// The narrowed search found nothing. Before ANY walking: crawl the
	// path-scoped BROWSE endpoint - the fix that killed the maven2
	// full-repo walk works on every format (measured 200 on raw too), and
	// it answers the yum-empty-index case scoped to the asked-for tree
	// instead of by paging the world. Only when browse cannot answer at
	// all does the old walk chain run, as the last resort it should
	// always have been.
	c.Debug.D1(1, "the narrowed group search found nothing under %s; "+
		"crawling the browse endpoint", want)
	// Only a crawl that FOUND something answers here. An empty or failed
	// crawl is ambiguous on these formats - a missing prefix and a Nexus
	// without the endpoint both read as 404 - so the walk chain keeps the
	// last word, exactly as before. (maven2 is different: there the browse
	// tree IS the repository, and its route above treats empty as empty.)
	if crawled, err := c.BrowseAssetsUnder(ctx, repository, want); err == nil && len(crawled) > 0 {
		return crawled, nil
	} else if err != nil {
		c.Debug.D1(1, "the browse crawl could not answer (%v); "+
			"falling back to a full repository walk", err)
	} else {
		c.Debug.D1(1, "the browse crawl found nothing; "+
			"falling back to a full repository walk")
	}

	out, err := c.listAssetsMatching(ctx, repository, "full-walk",
		map[string]string{"repository": repository},
		want, dirPrefix)
	if err != nil {
		// NOTHING is returned alongside the error.
		//
		// This used to hand back the partial listing with the cap error, which
		// paging.go forbids for a reason: a caller that checks only the results
		// treats a truncated listing as complete, and "is this on the server"
		// is precisely the question being answered.
		return nil, err
	}
	if len(out) > 0 {
		return out, nil
	}

	// The index found NOTHING. That is either an empty subtree or an index that
	// cannot see the repository, and those look identical from here - so ask
	// the repository itself before reporting nothing to fetch.
	//
	// Only on empty, so a healthy listing never pays for this. A pull that
	// found nothing is already about to do no work, which is what makes the
	// extra walk affordable exactly where it is needed.
	c.Debug.D1(1, "the search index listed nothing under %s; asking the assets API directly", want)
	extra, err := c.listAssetsUnderViaAssetsAPI(ctx, repository, want)
	if err != nil {
		// Same rule as FindAsset: the search listing already succeeded and
		// found nothing, so a fallback that cannot run leaves that answer in
		// place rather than turning an empty subtree into a failed command.
		c.Debug.D1(1, "the assets API fallback did not answer (%v); "+
			"keeping the search result, which was: nothing here", err)
		return out, nil
	}
	return extra, nil
}

// listAssetsMatching pages one search/assets query and keeps only the assets
// at or below dirPrefix. Shared by the narrowed and full-walk passes of
// ListAssetsUnder so the matching rule - the actual safety net - can never
// drift between the fast path and the fallback.
//
// label is "narrowed" or "full-walk", purely for the summary line this logs
// at -Debug1 regardless of outcome - which pass ran, how many pages it took
// and how long, is exactly what tells a person or an AI reading the log
// whether -Recurse did the cheap thing or paid for the whole repository.
func (c *Client) listAssetsMatching(ctx context.Context, repository, label string,
	params map[string]string, want, dirPrefix string) ([]Asset, error) {
	base := c.searchURL("search/assets", params)

	start := time.Now()
	var out []Asset
	page := 0
	err := c.paged(ctx, "listing "+repository, base, maxListPages,
		func(pageURL string) (string, bool, error) {
			page++
			var res assetSearchResult

			status, err := c.getJSON(ctx, pageURL, &res)
			if err != nil {
				return "", false, err
			}
			// A non-200 is an error, never an empty folder. Returning nothing
			// here would make a permissions failure look like "there is nothing
			// to fetch", and the run would report success having moved nothing.
			if status != http.StatusOK {
				return "", false, Classify(status, "listing %s (page %d): HTTP %d",
					repository, page, status)
			}
			for _, a := range res.Items {
				if a.Path == want || strings.HasPrefix(a.Path, dirPrefix) {
					out = append(out, a)
				}
			}
			return res.ContinuationToken, false, nil
		})
	elapsed := time.Since(start).Round(10 * time.Millisecond)
	if err != nil {
		c.Debug.D1(1, "%s listing under %s: failed after %d page(s), %s (%v)",
			label, want, page, elapsed, err)
		return nil, err
	}
	c.Debug.D1(1, "%s listing under %s: %d page(s), %d asset(s) matched, %s",
		label, want, page, len(out), elapsed)
	return out, nil
}

// maxListPages caps a full repository walk. Deliberately higher than the search
// cap because this legitimately pages a whole repository, but still bounded so
// a repeating token cannot spin forever.
const maxListPages = 2000

// AuthStatus is what CheckAuth found. Exactly one of three things is true:
// the access works (Authenticated), the server said no (a 401), or the server
// never answered as a Nexus at all (ServerFault). Keeping the third separate is
// the point - it says nothing about the credential.
type AuthStatus struct {
	// Authenticated means Nexus accepted the credential. It is true for a 403
	// as well as a 200: being refused a particular resource still proves the
	// login itself worked, and those two cases need completely different fixes.
	Authenticated bool
	Anonymous     bool
	StatusCode    int

	// ServerFault means the answer proves nothing about the credential:
	// the status was one a Nexus does not produce for this endpoint.
	ServerFault bool
	Detail      string
}

// CheckAuth asks Nexus whether the credential works, without transferring
// anything.
//
// WHY THERE IS NO "WHO AM I" ENDPOINT TO CALL
//
// Nexus has no universal identity endpoint that every account may read. The
// user-record API needs rights that a plain upload or download account does not
// have, so calling it reports a permissions failure for a credential that is
// perfectly good - which is exactly the wrong answer from a tool whose whole
// job is to tell you whether your credential is fine.
//
// So this asks for the repository list, and reads the STATUS rather than the
// body: 200 and 403 both mean the login was accepted, 401 means it was not.
func (c *Client) CheckAuth(ctx context.Context) (AuthStatus, error) {
	st := AuthStatus{Anonymous: c.Anonymous()}

	// Through do(), like every other request. CheckAuth used to issue its
	// own, which meant the one command people run to DIAGNOSE a setup was the
	// one command with neither retry nor the context-path recovery.
	resp, err := c.do(ctx, http.MethodGet, c.base()+"/service/rest/v1/repositories")
	if err != nil {
		return st, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if c.Debug != nil {
		// resp.Request, because do() built the request - and possibly rebuilt
		// it against a corrected base, which is the URL worth logging.
		c.Debug.HTTP(resp.Request.Method, resp.Request.URL.String(),
			resp.StatusCode, string(body))
	}

	st.StatusCode = resp.StatusCode
	switch resp.StatusCode {
	case http.StatusOK:
		st.Authenticated = true
		var repos []Repository
		if err := json.Unmarshal(body, &repos); err == nil {
			st.Detail = fmt.Sprintf("can see %d repositories", len(repos))
		} else {
			st.Detail = "accepted"
		}
	case http.StatusForbidden:
		// Worth stating plainly. A 403 here is a working login, and someone
		// debugging OIDC needs to know the credential half is already solved.
		st.Authenticated = true
		st.Detail = "credential accepted, but not allowed to list repositories"
	case http.StatusUnauthorized:
		if st.Anonymous {
			// The question asked was "does anonymous work", and this is the
			// server answering no.
			st.Detail = "anonymous access is not allowed here"
		} else {
			st.Detail = "credential rejected"
		}
	default:
		// 404, 500, 502... The server never answered as a Nexus, so this says
		// NOTHING about the credential. Folding it into the auth verdict blamed
		// the credential for a URL or server problem.
		st.ServerFault = true
		st.Detail = fmt.Sprintf("the server did not answer as a Nexus (HTTP %d)",
			resp.StatusCode)
	}
	return st, nil
}

// SetProxy points this client at a proxy that only nxrm-xfer uses.
//
// explicit is -Proxy or a profile's Proxy key; empty falls back to
// NXRM_XFER_PROXY and then to the standard HTTPS_PROXY / NO_PROXY handling Go
// already does. warn receives a message when the URL is usable but likely
// wrong - a socks5:// that should be socks5h://.
//
// An error means the URL cannot be parsed, and the caller should stop: a
// misspelled proxy silently ignored is how "could not reach Nexus" becomes an
// hour of network debugging.
func (c *Client) SetProxy(explicit, serverProxy string, warn func(string)) error {
	fn, err := proxyFunc(explicit, serverProxy, warn)
	if err != nil {
		return err
	}
	// THROUGH the User-Agent wrapper, not at it. A bare type assertion would
	// fail on every client New() builds, take the "somebody else's
	// Transport" branch below, and return nil having configured nothing -
	// the proxy accepted, reported as set, and ignored.
	tr, ok := baseTransport(c.HTTP.Transport).(*http.Transport)
	if !ok {
		// A caller supplied its own Transport - a test fake, usually. Honour
		// it rather than replacing it, and say nothing: silently discarding
		// someone else's Transport would be far worse than not proxying.
		return nil
	}
	tr.Proxy = fn
	return nil
}

// maxInMemoryAsset bounds FetchAsset. The published binaries are about 7 MB;
// 64 MB is generous for that and still refuses a server that would otherwise
// hand back an unbounded body. The same reasoning as the 32 MB cap on getJSON.
const maxInMemoryAsset = 64 << 20

// FetchAsset downloads one asset into memory.
//
// For SMALL, KNOWN artifacts only - a checksum file, a release binary about to
// be verified. Everything else goes through the streaming pull path, which is
// what keeps a 4 GB transfer inside 12 MB of RSS. Reading into memory here is
// deliberate for the self-update case: the bytes must be checksummed BEFORE
// anything is written over a working binary.
//
// THE CREDENTIAL IS ONLY SENT TO THE SAME HOST AS THE API. Nexus supplies the
// download URL, and a server that returned one pointing elsewhere would
// otherwise be handed the password. Same rule the pull path follows.
func (c *Client) FetchAsset(ctx context.Context, asset *Asset) ([]byte, error) {
	if asset == nil || asset.DownloadURL == "" {
		return nil, fmt.Errorf("asset has no download URL")
	}
	sendAuth := !c.Anonymous() && SameHost(c.base(), asset.DownloadURL)
	if !c.Anonymous() && !sendAuth {
		c.Debug.D1(1, "download URL is on another host; no credential sent: %s", asset.DownloadURL)
	}
	// Retried like every other request: a fresh request per attempt.
	resp, err := retry.Do(ctx, c.Retry, c.Debug, "download "+asset.Path, func() (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, asset.DownloadURL, nil)
		if err != nil {
			return nil, retry.Fatal(err)
		}
		if sendAuth {
			req.SetBasicAuth(c.Username, c.Password)
		}
		return c.HTTP.Do(req)
	})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, Classify(resp.StatusCode, "downloading %s: HTTP %d", asset.Path, resp.StatusCode)
	}

	// LimitReader with one byte of headroom, so "exactly at the cap" and "over
	// the cap" can be told apart instead of silently truncating.
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxInMemoryAsset+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxInMemoryAsset {
		return nil, fmt.Errorf("%s is larger than %d bytes; refusing to hold it in memory",
			asset.Path, maxInMemoryAsset)
	}
	return body, nil
}

// SameHost reports whether two URLs name the same authority: scheme, hostname
// and effective port.
//
// THE CREDENTIAL DECISION DEPENDS ON THIS, so it is exact rather than
// convenient. It lived in internal/xfer and was duplicated here by a weaker
// copy that compared u.Host with == - case-sensitive, and blind to default
// ports, so https://host and https://host:443 read as different authorities
// and the credential was withheld from the server it belonged to. One
// implementation, in the package that owns the client.
//
// A mismatch does not fail a download. It withholds the credential and says so:
// a legitimately proxied Nexus keeps working for anonymous content, and
// anything that truly needed the credential fails with a 401 naming the reason,
// rather than succeeding at the cost of the password.
func SameHost(apiBase, other string) bool {
	a, err := url.Parse(apiBase)
	if err != nil {
		return false
	}
	b, err := url.Parse(other)
	if err != nil {
		return false
	}
	// The PORT is part of this. Hostname() alone treated every port on the
	// API's host as the API, so a DownloadURL naming the same machine on a
	// different listener still got the password - and nothing says that
	// listener is the Nexus the credential was issued for.
	return strings.EqualFold(a.Hostname(), b.Hostname()) &&
		strings.EqualFold(a.Scheme, b.Scheme) &&
		effectivePort(a) == effectivePort(b)
}

// effectivePort is the port actually used on the wire: the explicit one, or the
// scheme's default. Without it https://host and https://host:443 would read as
// different authorities when they are the same listener.
func effectivePort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return "443"
	case "http":
		return "80"
	}
	return ""
}
