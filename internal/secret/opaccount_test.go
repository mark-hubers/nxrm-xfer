package secret

import (
	"net/http"
	"slices"
	"testing"
	"time"
)

// A plain build names no 1Password account. NewResolver used to carry one
// organisation's account URL, and every op:// lookup was sent there with
// --account - so the reference failed for anyone outside that organisation,
// with op's "account not found" and nothing pointing at this tool.
func TestNewResolverNamesNoOnePasswordAccount(t *testing.T) {
	r := NewResolver(http.DefaultClient, time.Unix(0, 0).UTC())
	if r.OnePasswordAccount != "" {
		t.Errorf("a new resolver carries the account %q, want none", r.OnePasswordAccount)
	}
}

// With no account named, op is left to use the one it is signed in to. With
// one named, it is passed exactly as before.
func TestOPArgsOnlyNameAnAccountWhenThereIsOne(t *testing.T) {
	const ref = "op://vault/item/field"

	if got, want := opArgs("", ref), []string{"read", ref}; !slices.Equal(got, want) {
		t.Errorf("no account: args = %q, want %q", got, want)
	}
	const account = "https://example.1password.com"
	if got, want := opArgs(account, ref), []string{"read", "--account", account, ref}; !slices.Equal(got, want) {
		t.Errorf("with account: args = %q, want %q", got, want)
	}
}
