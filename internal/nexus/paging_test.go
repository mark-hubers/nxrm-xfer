package nexus

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func testClient() *Client { return &Client{BaseURL: "http://example/nexus"} }

// A server that keeps returning the SAME continuation token is FAULTING.
//
// It is not paging and it is not finished, so the walk must stop AND SAY SO.
// This test used to assert the opposite - that the walk "should end the walk
// quietly" - which meant a faulting server made find answer "it is not there"
// for things that exist, and made a listing report a partial result as whole.
// Both callers are deciding whether something exists, and a quiet truncation is
// the confident wrong answer this tool exists to avoid.
//
// It also meant anyone fixing the code would be told by the suite that they had
// broken something intended.
func TestRepeatedTokenIsAnError(t *testing.T) {
	calls := 0
	err := testClient().paged(context.Background(), "listing", "http://example/x", 2000,
		func(string) (string, bool, error) {
			calls++
			return "same-token-every-time", false, nil
		})
	if err == nil {
		t.Fatal("a repeating token was reported as the end of the listing")
	}
	// The message has to say what happened, or it reads as a network fault.
	if !strings.Contains(err.Error(), "same continuation token") {
		t.Errorf("the error does not explain the fault: %v", err)
	}
	if !strings.Contains(err.Error(), "partial") {
		t.Errorf("the error does not say a partial result was refused: %v", err)
	}
	// Still stops promptly rather than looping to the page cap.
	if calls > 2 {
		t.Errorf("kept paging on a repeated token: %d calls", calls)
	}
}

func TestEmptyTokenEndsTheWalk(t *testing.T) {
	calls := 0
	err := testClient().paged(context.Background(), "listing", "http://example/x", 2000,
		func(string) (string, bool, error) {
			calls++
			return "", false, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Errorf("no token should mean one page, got %d", calls)
	}
}

func TestTokensAdvanceThroughPages(t *testing.T) {
	tokens := []string{"a", "b", "c", ""}
	var seen []string
	i := 0
	err := testClient().paged(context.Background(), "listing", "http://example/x", 2000,
		func(pageURL string) (string, bool, error) {
			seen = append(seen, pageURL)
			tok := tokens[i]
			i++
			return tok, false, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	if len(seen) != 4 {
		t.Fatalf("walked %d pages, want 4", len(seen))
	}
	// The first page carries no token; later ones carry the previous page's.
	if strings.Contains(seen[0], "continuationToken") {
		t.Errorf("first page carried a token: %s", seen[0])
	}
	for i, want := range []string{"a", "b", "c"} {
		if !strings.Contains(seen[i+1], "continuationToken="+want) {
			t.Errorf("page %d did not carry token %q: %s", i+2, want, seen[i+1])
		}
	}
}

// Exceeding the cap is an ERROR, never a quiet truncation.
//
// Silently returning the first N pages is indistinguishable from a complete
// answer, and every caller is deciding whether something exists.
func TestExceedingThePageCapIsAnError(t *testing.T) {
	i := 0
	err := testClient().paged(context.Background(), "listing tags", "http://example/x", 5,
		func(string) (string, bool, error) {
			i++
			// A token that keeps advancing, forever.
			return string(rune('a' + i)), false, nil
		})
	if err == nil {
		t.Fatal("ran past the cap and reported success")
	}
	for _, want := range []string{"listing tags", "5 pages", "partial"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not mention %q: %v", want, err)
		}
	}
}

func TestHandlerCanStopEarly(t *testing.T) {
	calls := 0
	err := testClient().paged(context.Background(), "searching", "http://example/x", 2000,
		func(string) (string, bool, error) {
			calls++
			// Found what it wanted on page one, with more pages available.
			return "more-pages-exist", true, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Errorf("stop was ignored: %d calls", calls)
	}
}

func TestHandlerErrorStopsTheWalk(t *testing.T) {
	boom := errors.New("HTTP 503")
	calls := 0
	err := testClient().paged(context.Background(), "listing", "http://example/x", 2000,
		func(string) (string, bool, error) {
			calls++
			return "", false, boom
		})
	if !errors.Is(err, boom) {
		t.Errorf("the handler's error was not returned: %v", err)
	}
	if calls != 1 {
		t.Errorf("kept paging after an error: %d calls", calls)
	}
}

// A base URL that already has a query gets & rather than a second ?.
func TestTokenSeparatorRespectsAnExistingQuery(t *testing.T) {
	for base, want := range map[string]string{
		"http://example/x":         "?",
		"http://example/x?repo=r":  "&",
		"http://example/x?a=1&b=2": "&",
	} {
		if got := tokenSeparator(base); got != want {
			t.Errorf("tokenSeparator(%q) = %q, want %q", base, got, want)
		}
	}
}

func TestTokenIsEscaped(t *testing.T) {
	// A token with a space or an ampersand must not change the meaning of the
	// URL. Servers do return opaque tokens, so this is not hypothetical.
	const raw = "a b&c=d"
	var pages []string
	err := testClient().paged(context.Background(), "listing", "http://example/x", 3,
		func(pageURL string) (string, bool, error) {
			pages = append(pages, pageURL)
			if len(pages) == 1 {
				return raw, false, nil
			}
			return "", false, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	if len(pages) != 2 {
		t.Fatalf("walked %d pages, want 2", len(pages))
	}
	second := pages[1]
	if strings.Contains(second, raw) {
		t.Errorf("token went in unescaped: %s", second)
	}
	if !strings.Contains(second, "continuationToken=a+b%26c%3Dd") &&
		!strings.Contains(second, "continuationToken=a%20b%26c%3Dd") {
		t.Errorf("token not escaped as expected: %s", second)
	}
	// One query separator only - a second ? would make the token part of the
	// path as far as the server is concerned.
	if strings.Count(second, "?") != 1 {
		t.Errorf("URL has %d question marks: %s", strings.Count(second, "?"), second)
	}
}
