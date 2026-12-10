package nexus

// THE SEARCH INDEX IS NOT THE REPOSITORY, AND ON A PROXY REPO IT LIES.
//
// find, the pull listing and the push skip-check all ask Nexus's asset SEARCH
// API. Search is served from an index, and an index can be stale, empty, or
// never built. Measured 2026-08-26 on the public NXRM: a yum PROXY repository
// whose search index returned NOTHING while its plain assets API listed 94
// files the repository was happily serving.
//
// In that state the tool was wrong in two directions at once, and neither was
// visible from an exit code:
//
//	find      answered exit 6, "not there, with authority", for a file that is
//	pull      listed nothing to fetch
//	push      re-uploaded something already present, destroying the Nexus
//	          timestamp that is the whole reason the skip exists
//
// This is the fallback. /service/rest/v1/assets?repository=NAME is served from
// the repository's own asset records rather than the index, so it sees what the
// repository will actually serve.
//
// IT RUNS ONLY AFTER SEARCH HAS ALREADY SAID NO. Two reasons, and the second is
// the one that decides the design: search with a name filter is a single cheap
// request, while this walks every asset in the repository. Making it the
// primary path would make every lookup pay for a rare failure. So the cost is
// borne only where search has already failed, which on a healthy repository is
// never.
//
// WHAT IS PRESERVED. The assets API returns the same asset objects search does
// - same path, same downloadUrl, same checksum block. So an asset found this
// way still verifies its checksum on download and still participates in the
// skip decision. The fallback recovers the ability to SEE a file; it does not
// weaken any promise made about one.

import (
	"context"
	"net/http"
	"strings"
)

// maxAssetsAPIPages caps the fallback walk.
//
// Deliberately the same bound as the search-based repository walk: this reaches
// for the same thing by another route, and a fallback that is allowed to run
// longer than the path it replaces would turn a slow answer into a hang.
const maxAssetsAPIPages = maxListPages

// assetsAPIURL builds the plain, non-search asset listing for one repository.
func (c *Client) assetsAPIURL(repository string) string {
	return c.searchURL("assets", map[string]string{"repository": repository})
}

// walkAssetsAPI pages the plain assets API, handing each page to keep.
//
// keep returns true to stop early. Stopping early is what makes the single-file
// lookup affordable: it can finish on page one rather than walking a repository
// to the end to confirm something it already found.
func (c *Client) walkAssetsAPI(ctx context.Context, repository, what string,
	keep func(assets []Asset) bool) error {

	page := 0
	return c.paged(ctx, what, c.assetsAPIURL(repository), maxAssetsAPIPages,
		func(pageURL string) (string, bool, error) {
			page++
			// Reset per page: json.Unmarshal leaves ABSENT fields untouched, so
			// a continuation token from an earlier page would otherwise survive
			// into a response that does not carry one.
			var res assetSearchResult

			status, err := c.getJSON(ctx, pageURL, &res)
			if err != nil {
				return "", false, err
			}
			// A non-200 is an ERROR, never an empty repository - the same rule
			// the search paths follow. A 403 reported as "nothing here" would
			// make the caller conclude the file needs transferring, turning a
			// permissions problem into a silent re-upload.
			if status != http.StatusOK {
				return "", false, Classify(status,
					"%s (assets API page %d): HTTP %d", what, page, status)
			}
			c.Debug.D1(2, "assets API page %d: %d item(s)", page, len(res.Items))

			if keep(res.Items) {
				return "", true, nil
			}
			return res.ContinuationToken, false, nil
		})
}

// findAssetViaAssetsAPI looks for one exact path without consulting the index.
//
// A nil asset with a nil error means the repository really does not hold it -
// the same contract FindAsset itself has, so the caller does not learn which
// route answered.
func (c *Client) findAssetViaAssetsAPI(ctx context.Context, repository, wantPath string) (*Asset, error) {
	var found *Asset
	err := c.walkAssetsAPI(ctx, repository,
		"looking for "+wantPath+" in "+repository,
		func(items []Asset) bool {
			if a := matchPath(items, wantPath); a != nil {
				found = a
				return true
			}
			return false
		})
	if err != nil {
		return nil, err
	}
	return found, nil
}

// listAssetsUnderViaAssetsAPI is the subtree listing without the index.
//
// The prefix matching is deliberately identical to the search-based walk,
// trailing slash included, so a folder named "lib" cannot also match "libexec"
// here while being correctly excluded there. Two matchers that disagree would
// be worse than one that is occasionally slow.
func (c *Client) listAssetsUnderViaAssetsAPI(ctx context.Context, repository, want string) ([]Asset, error) {
	dirPrefix := strings.TrimRight(want, "/") + "/"

	var out []Asset
	err := c.walkAssetsAPI(ctx, repository, "listing "+repository,
		func(items []Asset) bool {
			for _, a := range items {
				if a.Path == want || strings.HasPrefix(a.Path, dirPrefix) {
					out = append(out, a)
				}
			}
			// Never stop early: a subtree can have matches on any page, and
			// stopping at the first would silently truncate the listing.
			return false
		})
	if err != nil {
		// NOTHING is returned alongside the error, for the reason paging.go
		// gives: a caller that checks only the results would treat a truncated
		// listing as complete.
		return nil, err
	}
	return out, nil
}
