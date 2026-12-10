package nexus

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"

	"github.com/mark-hubers/nxrm-xfer/internal/retry"
)

// Tag is a Nexus tag and its attributes.
type Tag struct {
	Name       string         `json:"name"`
	Attributes map[string]any `json:"attributes,omitempty"`
	FirstCreat string         `json:"firstCreated,omitempty"`
	LastUpdate string         `json:"lastUpdated,omitempty"`
}

// TagResult is what an associate or disassociate call reports back.
type TagResult struct {
	// Components the server said it touched. Nexus returns the list, and it is
	// worth showing: "tagged 0 components" and "tagged 400" are both plausible
	// outcomes of a filter that was not what you meant.
	Components []ComponentRef
}

// ComponentRef is one component the server said it touched.
type ComponentRef struct {
	Name       string `json:"name"`
	Group      string `json:"group"`
	Version    string `json:"version"`
	Repository string `json:"repository"`
}

// componentList reads a touched-component list under EITHER key Nexus uses.
//
// The tag endpoints and the staging endpoint return the same shape under
// different names, and which one a given Nexus version sends is not something
// this code can know. Reading only one of them is silently wrong when it
// guesses: json.Unmarshal ignores unknown fields, so it SUCCEEDS, the list
// comes back empty, and the caller reports "tagged 0 component(s)" after
// tagging four hundred.
//
// Reading both is correct either way, and needs no server to confirm.
type componentList struct {
	Items      []ComponentRef `json:"items"`
	Components []ComponentRef `json:"components"`
}

// found returns whichever key the server actually used, and whether either did.
//
// A body that parsed but has nothing under either name means the shape was not
// understood. That is reported as an unknown count, never as zero - both
// callers only get here after a preview that matched something, so an empty
// list is not a filter that came back empty.
func (l componentList) found() ([]ComponentRef, bool) {
	if len(l.Items) > 0 {
		return l.Items, true
	}
	if len(l.Components) > 0 {
		return l.Components, true
	}
	return nil, false
}

// ListTags returns every tag on the server.
func (c *Client) ListTags(ctx context.Context) ([]Tag, error) {
	var out struct {
		Items             []Tag  `json:"items"`
		ContinuationToken string `json:"continuationToken"`
	}

	var all []Tag
	err := c.paged(ctx, "listing tags", c.base()+"/service/rest/v1/tags", maxListPages,
		func(pageURL string) (string, bool, error) {
			// The WHOLE struct is reset each page, not just Items.
			//
			// json.Unmarshal leaves fields ABSENT from the response untouched.
			// The last page carries no continuationToken, so a stale one
			// survived the decode and the walk asked for it again.
			out.Items = nil
			out.ContinuationToken = ""

			status, err := c.getJSON(ctx, pageURL, &out)
			if err != nil {
				return "", false, err
			}
			if status != http.StatusOK {
				return "", false, Classify(status, "listing tags: HTTP %d", status)
			}
			all = append(all, out.Items...)
			return out.ContinuationToken, false, nil
		})
	if err != nil {
		return nil, err
	}
	return all, nil
}

// GetTag returns one tag, or nil when it does not exist.
//
// A missing tag is NOT an error: asking whether a tag exists is a normal thing
// to do, and making the caller distinguish a 404 from a real failure by parsing
// an error string is how that check gets written wrong.
func (c *Client) GetTag(ctx context.Context, name string) (*Tag, error) {
	var t Tag
	u := c.base() + "/service/rest/v1/tags/" + url.PathEscape(name)
	status, err := c.getJSON(ctx, u, &t)
	if err != nil {
		return nil, err
	}
	switch status {
	case http.StatusOK:
		return &t, nil
	case http.StatusNotFound:
		return nil, nil
	default:
		return nil, Classify(status, "getting tag %q: HTTP %d", name, status)
	}
}

// CreateTag makes a new tag with optional attributes.
func (c *Client) CreateTag(ctx context.Context, name string, attributes map[string]any) error {
	if name == "" {
		return fmt.Errorf("a tag needs a name")
	}
	body, err := json.Marshal(Tag{Name: name, Attributes: attributes})
	if err != nil {
		return err
	}
	status, resp, err := c.send(ctx, http.MethodPost,
		c.base()+"/service/rest/v1/tags", "application/json", body)
	if err != nil {
		return err
	}
	// 204 and 200 both mean it worked, depending on version. Anything else is a
	// failure and must be reported as one.
	if status != http.StatusNoContent && status != http.StatusOK {
		return ClassifyBody(status, resp, "creating tag %q: HTTP %d %s", name, status, resp)
	}
	return nil
}

// DeleteTag removes a tag. It does not remove the components carrying it.
func (c *Client) DeleteTag(ctx context.Context, name string) error {
	if name == "" {
		return fmt.Errorf("a tag needs a name")
	}
	status, resp, err := c.send(ctx, http.MethodDelete,
		c.base()+"/service/rest/v1/tags/"+url.PathEscape(name), "", nil)
	if err != nil {
		return err
	}
	if status != http.StatusNoContent && status != http.StatusOK {
		return ClassifyBody(status, resp, "deleting tag %q: HTTP %d %s", name, status, resp)
	}
	return nil
}

// AssociateTag applies a tag to every component the query matches.
//
// The query is checked for emptiness by the caller before this runs. An empty
// one would tag an entire repository, and the server would report success.
func (c *Client) AssociateTag(ctx context.Context, name string, q *Query) (*TagResult, error) {
	return c.tagAssociation(ctx, http.MethodPost, name, q, "associating")
}

// DisassociateTag removes a tag from every component the query matches.
func (c *Client) DisassociateTag(ctx context.Context, name string, q *Query) (*TagResult, error) {
	return c.tagAssociation(ctx, http.MethodDelete, name, q, "disassociating")
}

func (c *Client) tagAssociation(ctx context.Context, method, name string, q *Query, verb string) (*TagResult, error) {
	if name == "" {
		return nil, fmt.Errorf("a tag needs a name")
	}
	if err := q.MustNarrowBeyondRepository(verb + " a tag"); err != nil {
		return nil, err
	}
	u := fmt.Sprintf("%s/service/rest/v1/tags/associate/%s?%s",
		c.base(), url.PathEscape(name), q.Build())

	status, resp, err := c.send(ctx, method, u, "", nil)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK && status != http.StatusNoContent {
		return nil, ClassifyBody(status, resp, "%s tag %q: HTTP %d %s", verb, name, status, resp)
	}

	// An empty body means the count is UNKNOWN, not zero.
	//
	// Nexus answers 204 for these on some versions, and a 204 carries no body.
	// Returning a zero-valued result made the caller print "tagged 0
	// component(s)" after a successful bulk operation. nil with no error is the
	// established way to say "it worked and I cannot tell you how many".
	if len(resp) == 0 {
		return nil, nil
	}

	// A body that will not parse is not fatal - the operation already
	// succeeded, and turning a completed change into an error would be worse.
	// But nil, nil is indistinguishable from a successful parse, so the caller
	// invented a count instead of admitting it did not have one.
	//
	// nil with no error now means exactly one thing: it worked, and the count
	// is unknown. The caller says so.
	var list componentList
	if err := json.Unmarshal([]byte(resp), &list); err != nil {
		c.Debug.D1(1, "%s succeeded but the response did not parse: %v", verb, err)
		return nil, nil
	}
	touched, ok := list.found()
	if !ok {
		// Parsed, and nothing under either key. The shape was not understood,
		// and reporting that as zero would be a confident wrong answer.
		c.Debug.D1(1, "%s succeeded but no component list was recognised in the response", verb)
		return nil, nil
	}
	return &TagResult{Components: touched}, nil
}

// send performs a request with a body and returns the status and response text.
//
// It exists because the read helpers only cover bodyless GETs, and every
// mutating call here needs the SAME status handling. Sonatype's own client
// writes that check inline at each call site and got it wrong in at least one
// place - the upload path returns success on a 400.
func (c *Client) send(ctx context.Context, method, u, contentType string, body []byte) (int, string, error) {
	// RETRIED, like every other call. This was a bare c.HTTP.Do until
	// 2026-08-27, so promote and every tag verb gave up on the FIRST 429 or
	// 5xx - while nxrm-xfer.md, the README, and the -AiHelp briefing all said
	// transient failures retry four times. -AiHelp is a MACHINE contract, and
	// an agent that trusts it branches wrongly on a promotion that hit one
	// 502 from a load balancer.
	//
	// A CONSTRUCTOR, NOT A REQUEST, AND HERE IT IS LOAD-BEARING.
	//
	// client.go's own retry says why it takes a closure: "Reusing one request
	// works for a bodyless GET and breaks silently the day this grows a body,
	// because a consumed body cannot be re-read." This path IS that day. Hand
	// the same *http.Request back to the transport and attempt one sends the
	// payload, attempts two onward send nothing, and nothing complains -- an
	// empty body is a well-formed request, so Nexus answers 400 and the run
	// reports a bad request instead of the transient it actually hit.
	// bytes.NewReader is rebuilt per attempt from the []byte the caller
	// already holds, so replay costs nothing.
	//
	// SAFE TO REPLAY. retry.Retryable only fires on a transient status or a
	// network error, and the mutations behind this helper are idempotent by
	// nature: applying a tag twice leaves one tag, and a staging move that
	// already happened moves nothing the second time. The commands also report
	// the SERVER's count afterwards rather than a predicted one, so a replayed
	// call cannot inflate what gets printed.
	resp, err := retry.Do(ctx, c.Retry, c.Debug, method+" "+u, func() (*http.Response, error) {
		var reader io.Reader
		if body != nil {
			reader = bytes.NewReader(body)
		}
		req, err := http.NewRequestWithContext(ctx, method, u, reader)
		if err != nil {
			// LOCAL, and it will fail identically next time. Retrying only
			// delays the same error by the length of the schedule.
			return nil, retry.Fatal(err)
		}
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		req.Header.Set("Accept", "application/json")
		if !c.Anonymous() {
			req.SetBasicAuth(c.Username, c.Password)
		}
		return c.HTTP.Do(req)
	})
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = resp.Body.Close() }()

	out, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return resp.StatusCode, "", err
	}
	c.Debug.HTTP(method, u, resp.StatusCode, string(out))
	return resp.StatusCode, string(out), nil
}
