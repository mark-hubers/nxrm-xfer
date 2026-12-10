package secret

import (
	"strings"
	"testing"
)

// Secret shapes. The old code accepted only {"id","pw"} and any other shape
// parsed cleanly into two empty strings - so the failure surfaced much later as
// a 401 from Nexus, which sends the reader to the wrong system.
func TestSecretShapes(t *testing.T) {
	const name = "team/nexus/serviceid/upload-team-allrepo"

	for _, c := range []struct {
		what     string
		name     string
		body     string
		override string
		user     string
		pass     string
		shape    string
	}{
		{what: "id/pw convention", name: name,
			body: `{"id":"acct","pw":"secret"}`, user: "acct", pass: "secret", shape: "id/pw"},

		{what: "AWS generated", name: name,
			body: `{"username":"acct","password":"secret"}`, user: "acct", pass: "secret",
			shape: "username/password"},

		{what: "short form", name: name,
			body: `{"user":"acct","pass":"secret"}`, user: "acct", pass: "secret", shape: "user/pass"},

		{what: "extra fields are ignored", name: name,
			body: `{"engine":"nexus","host":"x","id":"acct","pw":"secret"}`,
			user: "acct", pass: "secret", shape: "id/pw"},

		{what: "id/pw wins when several shapes are present", name: name,
			body: `{"id":"right","pw":"right-pw","username":"wrong","password":"wrong-pw"}`,
			user: "right", pass: "right-pw", shape: "id/pw"},

		{what: "explicit override", name: name,
			body: `{"login":"acct","secret":"s"}`, override: "login,secret",
			user: "acct", pass: "s", shape: "login/secret, as given"},

		// A plain-string secret is common, and existing ARNs already
		// end in the account name. Same rule as the 1Password path.
		{what: "plain string, account from the name", name: name,
			body: "just-the-password", user: "upload-team-allrepo", pass: "just-the-password",
			shape: "plain string, account from the secret name"},

		{what: "plain string with surrounding whitespace", name: name,
			body: "  padded-password\n", user: "upload-team-allrepo", pass: "padded-password",
			shape: "plain string, account from the secret name"},
	} {
		t.Run(c.what, func(t *testing.T) {
			u, p, shape, err := readSecretShape(c.name, c.body, c.override)
			if err != nil {
				t.Fatalf("%s: %v", c.what, err)
			}
			if u != c.user || p != c.pass {
				t.Errorf("got %q/%q, want %q/%q", u, p, c.user, c.pass)
			}
			// The shape is reported in debug. Naming which one matched is what
			// turns "the password is wrong" into an answer.
			if shape != c.shape {
				t.Errorf("shape = %q, want %q", shape, c.shape)
			}
		})
	}
}

func TestUnknownShapeListsTheFieldsItFound(t *testing.T) {
	_, _, _, err := readSecretShape("s", `{"clientId":"a","clientSecret":"b"}`, "")
	if err == nil {
		t.Fatal("accepted a secret with no recognised pair")
	}
	// Field NAMES are not secret and values are never shown. Listing them is
	// the difference between "it failed" and "here is what you actually have".
	for _, want := range []string{"clientId", "clientSecret", "-SecretKeys"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not mention %q: %v", want, err)
		}
	}
	if strings.Contains(err.Error(), `"b"`) {
		t.Error("a secret VALUE appeared in the error message")
	}
}

func TestOverrideMustNameTwoFields(t *testing.T) {
	for _, bad := range []string{"onlyone", "a,", ",b", "a,b,c", " , "} {
		if _, _, _, err := readSecretShape("s", `{"a":"1","b":"2"}`, bad); err == nil {
			t.Errorf("accepted -SecretKeys %q", bad)
		}
	}
}

func TestOverrideNamingMissingFieldsIsExplained(t *testing.T) {
	_, _, _, err := readSecretShape("s", `{"a":"1","b":"2"}`, "x,y")
	if err == nil {
		t.Fatal("accepted an override naming absent fields")
	}
	if !strings.Contains(err.Error(), "a, b") {
		t.Errorf("error does not list the fields that exist: %v", err)
	}
}

func TestEmptySecretIsRefused(t *testing.T) {
	if _, _, _, err := readSecretShape("s", "   ", ""); err == nil {
		t.Error("accepted an empty secret")
	}
}

func TestPlainStringWithNoAccountInTheNameIsRefused(t *testing.T) {
	// No slash in the name means there is no username to derive, and guessing
	// one would send a wrong account to Nexus and report a permissions problem.
	_, _, _, err := readSecretShape("flatname", "a-password", "")
	if err == nil {
		t.Fatal("derived a username from a name with no account suffix")
	}
	if !strings.Contains(err.Error(), "id") {
		t.Errorf("error does not say what to do instead: %v", err)
	}
}

func TestNonStringFieldsAreNotUsed(t *testing.T) {
	// A numeric or nested value is not a credential. Coercing it would produce
	// a plausible-looking username that matches anything.
	if _, _, _, err := readSecretShape("s", `{"id":123,"pw":{"a":1}}`, ""); err == nil {
		t.Error("accepted non-string fields as a credential")
	}
}
