package nexus

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strings"
)

// The context path problem, and why this file exists.
//
// Nexus can be served from the root or from a prefix - /nexus is the common
// one, set with NEXUS_CONTEXT in the container or nexus-context-path in
// nexus.properties. Nexus 2.x defaulted to /nexus, 3.x defaults to root, and
// anyone who migrated and kept the old path now has a URL that disagrees with
// every example in the documentation.
//
// Getting it wrong does not fail in a way that points at the cause. Every
// request 404s, and a 404 from a repository manager reads as "that artifact is
// not here". The tool refuses to treat it as absence - that guard is in
// FindAsset - so it reports an honest error, and the error still sends the
// reader hunting for the artifact instead of the URL.
//
// This is not a hypothetical. In this estate alone the same mistake has landed
// three times: a docker-compose healthcheck that never got the prefix, a
// Jenkins config where the maven and raw URLs lacked it while the npm ones
// beside them had it, and once while writing this file.
//
// Sonatype does not solve it. Their generated Go client takes a base URL and
// believes it. So the fix belongs here.

// contextPath is the prefix worth trying. Exactly one alternate is ever
// attempted: this is a diagnosis, not a search.
const contextPath = "/nexus"

// NormaliseBaseURL cleans up a base URL that was pasted rather than typed.
//
// People copy the address out of the browser or out of the API docs, and both
// carry things that are not part of a base URL. Fixing that here costs nothing
// and removes a whole class of "it 404s and I cannot see why".
//
// It is deliberately conservative: it only removes suffixes that CANNOT be part
// of a base URL. It never adds anything, and it never guesses a host.
//
// Trailing slashes matter more than they used to. Nexus 3.81 moved to Jetty 12,
// which parses URLs strictly, so a base ending in "/" produces "//service/..."
// and is rejected outright where older versions accepted it.
func NormaliseBaseURL(raw string) string {
	s := strings.TrimSpace(raw)

	// A UI address: https://host/nexus/#browse/browse:repo
	if i := strings.Index(s, "#"); i >= 0 {
		s = s[:i]
	}
	// Query string on a pasted API call.
	if i := strings.Index(s, "?"); i >= 0 {
		s = s[:i]
	}
	// Pasted from the API docs or a curl line: .../service/rest/v1/...
	if i := strings.Index(s, "/service/"); i >= 0 {
		s = s[:i]
	}
	// Pasted from a browse or download URL: .../repository/<name>/...
	if i := strings.Index(s, "/repository/"); i >= 0 {
		s = s[:i]
	}

	return strings.TrimRight(s, "/")
}

// base is the base URL to build requests from.
//
// Read through a method rather than the field because resolveContextPath can
// replace it mid-run. Every worker builds URLs from this, so an unsynchronised
// field would be a data race the moment a transfer runs in parallel.
func (c *Client) base() string {
	c.baseMu.RLock()
	defer c.baseMu.RUnlock()
	if c.resolvedBase != "" {
		return c.resolvedBase
	}
	return c.BaseURL
}

// Base is the base URL in effect, after any context-path correction.
//
// Exported because package xfer builds the upload URL itself and needs the
// SAME base every other request uses. It did not, which meant a corrected
// context path was announced and then ignored by the only write path.
func (c *Client) Base() string { return c.base() }

// otherContextPath returns the one alternate worth trying: /nexus added when
// absent, removed when present. There is always exactly one.
func otherContextPath(base string) string {
	if strings.HasSuffix(base, contextPath) {
		return strings.TrimSuffix(base, contextPath)
	}
	return base + contextPath
}

// resolveContextPath reacts to a 404 by testing whether the OTHER context path
// answers, and adopts it if it does.
//
// It runs at most once per client, whatever the outcome. A second 404 after a
// successful resolution is a real 404 about a real path, and re-probing it
// would turn every genuine not-found into an extra request.
//
// It returns the URL the caller should retry, and whether to retry at all.
//
// WHY THIS IS NOT A GUESS. It tries exactly one alternate, it verifies that
// alternate against the status endpoint before adopting it, and it always says
// what it did. A correction nobody is told about is just a different way to be
// wrong: the run would work and the profile would stay broken.
func (c *Client) resolveContextPath(ctx context.Context, failed string) (string, bool) {
	c.baseMu.Lock()
	if c.baseTried {
		// A LOSER OF THE RACE MUST NOT ACCEPT ITS OWN 404 AS FINAL.
		//
		// This used to return false here, which sent the caller's raw 404 back
		// as a normal response. Under -Concurrency that is most of the run:
		// every worker hits the wrong base at the same moment, ONE of them
		// probes, and all the others were told there was nothing to retry -
		// microseconds before the corrected base landed. Measured with eight
		// goroutines against a server that answers only on /nexus:
		//
		//     probes=1  wrongHits=8  failed=7 of 8
		//
		// So a URL typo the tool exists to paper over became exit 5, "some
		// files transferred, some failed", and only above the default
		// concurrency - which is why it was never seen.
		//
		// The losers now WAIT for the probe they did not get to run, then use
		// its answer. baseDone is closed by the winner whatever the outcome, so
		// a probe that finds nothing releases them just as promptly.
		done := c.baseDone
		c.baseMu.Unlock()
		if done != nil {
			select {
			case <-done:
			case <-ctx.Done():
				// Cancelled mid-wait. Nothing to retry against, and the
				// caller's own context error will surface next.
				return "", false
			}
		}
		return c.retryAgainstResolvedBase(failed)
	}
	c.baseTried = true
	// Created BEFORE the lock is released, so no loser can observe baseTried
	// without also seeing the channel it must wait on.
	c.baseDone = make(chan struct{})
	done := c.baseDone
	current := c.BaseURL
	if c.resolvedBase != "" {
		current = c.resolvedBase
	}
	c.baseMu.Unlock()

	// Whatever happens below - adopted, rejected, network error, bad request -
	// the waiters are released. A probe that fails must not leave them blocked
	// on a correction that is never coming.
	defer close(done)

	alt := otherContextPath(current)
	if alt == current {
		return "", false
	}

	// The status endpoint, because it needs no credential and no repository to
	// exist. A 401 here still proves the path is right - the server is
	// answering as a Nexus rather than as a 404.
	probe := alt + "/service/rest/v1/status"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, probe, nil)
	if err != nil {
		return "", false
	}
	if !c.Anonymous() {
		req.SetBasicAuth(c.Username, c.Password)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return "", false
	}
	defer resp.Body.Close()
	c.Debug.HTTP(http.MethodGet, probe, resp.StatusCode, "")

	// Only these prove a NEXUS answered. 200 is the status endpoint working;
	// 401 and 403 mean it is there and asking who we are, which answers the
	// only question being put to it.
	//
	// Anything else - 404, but also a 502 or 503 from a load balancer, or a
	// front end that answers 200-ish to everything - proves nothing about the
	// path. Adopting on a gateway error would flip the base for the whole run
	// while telling the reader their URL is wrong, which is two wrong answers
	// for the price of one.
	switch resp.StatusCode {
	case http.StatusOK, http.StatusUnauthorized, http.StatusForbidden:
	default:
		return "", false
	}

	c.baseMu.Lock()
	c.resolvedBase = alt
	c.baseMu.Unlock()

	// STDERR, not stdout: stdout is the results stream.
	fmt.Fprintf(os.Stderr,
		"   -WARNING- the Nexus context path in -RepoServerUrl looks wrong.\n"+
			"             %s returned 404\n"+
			"             %s answered\n"+
			"             Using %s for this run. To make it permanent:\n"+
			"\n"+
			"                 -RepoServerUrl %s\n"+
			"\n"+
			"             or add a profile to .nxrm-xfer.conf and use -Profile:\n"+
			"\n"+
			"                 [prod]\n"+
			"                 RepoServerUrl = %s\n\n",
		failed, probe, alt, alt, alt)

	// Rebuild the failed URL against the base that works.
	return strings.Replace(failed, current, alt, 1), true
}

// retryAgainstResolvedBase rebuilds a failed URL against a correction somebody
// else discovered.
//
// It is what a caller that lost the probe race uses once the winner is done.
// The rewrite is only offered when the URL actually carries the base that was
// replaced: a 404 on a path that is already correct is a real 404 about a real
// path, and retrying it identically would be one wasted request per worker with
// the same answer at the end.
func (c *Client) retryAgainstResolvedBase(failed string) (string, bool) {
	c.baseMu.RLock()
	alt := c.resolvedBase
	c.baseMu.RUnlock()

	if alt == "" || alt == c.BaseURL {
		// The probe ran and adopted nothing. The 404 stands, which is the same
		// answer this function's caller would have given before.
		return "", false
	}

	// ALREADY CORRECTED MEANS THE 404 IS REAL. THIS TEST IS NOT OPTIONAL.
	//
	// One of the two bases is a PREFIX of the other - that is what adding or
	// removing /nexus means - so "does this URL carry the old base" is true of
	// a corrected URL as well, and cannot be the question.
	//
	// Asking it that way built /nexus/nexus/service/..., which 404s, which
	// comes back here, which appends another one. The stack from the suite had
	// url.Parse on a 158 KB URL. That is a worse failure than the race being
	// fixed: seven workers reporting a real error, against one worker looping
	// until something gives.
	//
	// So the test is whether the correction is ALREADY IN this URL.
	if strings.HasPrefix(failed, alt) {
		return "", false
	}
	if !strings.HasPrefix(failed, c.BaseURL) {
		return "", false
	}
	return strings.Replace(failed, c.BaseURL, alt, 1), true
}
