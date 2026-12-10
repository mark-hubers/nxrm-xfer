package nexus

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// StagingResult is what a move reports back.
type StagingResult struct {
	Components []ComponentRef
}

// StagingMove promotes every component the query matches into destination.
//
// This is the promotion step: content is moved from a staging repository into a
// released one, without re-uploading the bytes. That is the point - the artifact
// that was tested is byte-for-byte the artifact that ships.
//
// # THE QUERY IS CHECKED BEFORE ANYTHING IS SENT
//
// A move with no filter moves the entire source repository, and Nexus reports
// success. That failure does not look like a failure; it looks like a very
// effective promotion. MustNarrowBeyondRepository is the guard, and it runs here
// rather than only in the command layer so it cannot be bypassed by a future
// caller.
//
// It is the STRICTER guard on purpose: -Repository is required on every move, so
// the plain empty-filter check could never fire on the mistake that actually
// happens. Only -WholeRepository gets past it.
func (c *Client) StagingMove(ctx context.Context, destination string, q *Query) (*StagingResult, error) {
	if destination == "" {
		return nil, fmt.Errorf("a destination repository is required")
	}
	if err := q.MustNarrowBeyondRepository("a staging move"); err != nil {
		return nil, err
	}

	u := fmt.Sprintf("%s/service/rest/v1/staging/move/%s?%s",
		c.base(), url.PathEscape(destination), q.Build())

	status, resp, err := c.send(ctx, http.MethodPost, u, "application/json", nil)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK && status != http.StatusNoContent {
		// Named plainly. A 403 here is a missing privilege on the DESTINATION
		// repository more often than on the source, and that is not obvious.
		return nil, ClassifyBody(status, resp, "moving to %q: HTTP %d %s", destination, status, resp)
	}

	// An empty body means the count is unknown, not zero. See AssociateTag.
	if len(resp) == 0 {
		return nil, nil
	}

	// The move already happened. Losing the component list costs the report,
	// not the operation - so this is not an error.
	//
	// nil with no error means exactly one thing: it worked and the count is
	// unknown. The caller reports that rather than falling back to the preview
	// count, which is not the same number.
	var list componentList
	if err := json.Unmarshal([]byte(resp), &list); err != nil {
		c.Debug.D1(1, "the move succeeded but the response did not parse: %v", err)
		return nil, nil
	}
	touched, ok := list.found()
	if !ok {
		c.Debug.D1(1, "the move succeeded but no component list was recognised in the response")
		return nil, nil
	}
	return &StagingResult{Components: touched}, nil
}

// PreviewMatches lists the components a query would affect, changing nothing.
//
// This is what makes -Dryrun meaningful for promotion. Every other command in
// this tool can be reasoned about from a local file listing; a staging move
// cannot, because what it touches lives entirely on the server. Being able to
// see the list BEFORE moving it is the difference between a promotion and a
// discovery.
func (c *Client) PreviewMatches(ctx context.Context, q *Query) ([]Component, error) {
	var out struct {
		Items             []Component `json:"items"`
		ContinuationToken string      `json:"continuationToken"`
	}

	var all []Component
	err := c.paged(ctx, "searching", c.base()+"/service/rest/v1/search?"+q.Build(),
		maxListPages, func(pageURL string) (string, bool, error) {
			// Reset the whole struct: absent fields survive an Unmarshal.
			out.Items = nil
			out.ContinuationToken = ""

			status, err := c.getJSON(ctx, pageURL, &out)
			if err != nil {
				return "", false, err
			}
			if status != http.StatusOK {
				return "", false, Classify(status, "searching: HTTP %d", status)
			}
			all = append(all, out.Items...)
			return out.ContinuationToken, false, nil
		})
	if err != nil {
		return nil, err
	}
	return all, nil
}

// Component is one component as the search API reports it.
type Component struct {
	ID         string   `json:"id"`
	Repository string   `json:"repository"`
	Format     string   `json:"format"`
	Group      string   `json:"group"`
	Name       string   `json:"name"`
	Version    string   `json:"version"`
	Tags       []string `json:"tags"`
}

// Coordinates renders a component the way a person refers to one. A raw
// component's name is already its full path, group folder included, so the
// group is not put in front of it a second time.
func (c Component) Coordinates() string {
	s := c.Name
	if c.Group != "" && !strings.HasPrefix(c.Name, c.Group+"/") {
		s = c.Group + "/" + c.Name
	}
	if c.Version != "" {
		s += ":" + c.Version
	}
	return s
}
