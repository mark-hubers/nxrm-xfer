package nexus

import (
	"context"
	"fmt"
	"net/url"
	"strings"
)

// Continuation-token paging, in one place.
//
// WHY THIS EXISTS
//
// There were four of these loops and they had DRIFTED. Two guarded against a
// server returning the same token forever; two did not, because they were
// written later and the guard was not carried across. One of those later copies
// then hit an unrelated bug and spun to the page cap - and the fix landed only
// in the copy being looked at.
//
// Four copies that disagree are worse than four identical copies: whichever one
// you are reading looks correct, and the next reader fixes a different one.
//
// The two rules that must never differ live here now:
//
//	a token that does not ADVANCE ends the walk
//	a walk that exceeds the page cap is an ERROR, never a quiet truncation
//
// The second matters more than it looks. Silently returning the first N pages
// of a listing is indistinguishable from a complete answer, and every caller
// here is deciding whether something exists.

// pageHandler receives the URL for one page. It returns the continuation token
// that page carried, and whether the walk can stop early.
type pageHandler func(pageURL string) (token string, stop bool, err error)

// paged walks a paged listing, calling fn once per page.
//
// what describes the operation for the error message, e.g. "listing tags".
func (c *Client) paged(ctx context.Context, what, base string, maxPages int, fn pageHandler) error {
	token := ""
	for page := 1; page <= maxPages; page++ {
		// Checked between pages. The handler's own request carries the
		// context, so a cancellation lands mid-page - but a walk of two
		// thousand pages should also stop between them rather than issuing
		// one more request that is already doomed.
		if err := ctx.Err(); err != nil {
			return err
		}
		u := base
		if token != "" {
			u += tokenSeparator(base) + "continuationToken=" + url.QueryEscape(token)
		}

		next, stop, err := fn(u)
		if err != nil {
			return err
		}
		if stop {
			return nil
		}
		// An EMPTY token means the end of the listing. That is success.
		if next == "" {
			return nil
		}
		// A token identical to the one just used means the server is not
		// advancing. That is a FAULT, and it must not be reported as the end of
		// the listing.
		//
		// It used to return nil, so a faulting server made find answer "it is
		// not there" and a listing answer "that is all of it" - the exact quiet
		// truncation the rule above forbids, arrived at from the other side.
		// Both callers are deciding whether something exists.
		if next == token {
			return fmt.Errorf(
				"%s: the server returned the same continuation token twice, so the\n"+
					"            listing cannot be completed. Refusing to report a partial\n"+
					"            result as a whole one", what)
		}
		token = next
	}
	return fmt.Errorf(
		"%s: more than %d pages. Refusing to report a partial listing as a complete one",
		what, maxPages)
}

// tokenSeparator picks ? or & depending on whether the URL already has a query.
func tokenSeparator(u string) string {
	if strings.Contains(u, "?") {
		return "&"
	}
	return "?"
}
