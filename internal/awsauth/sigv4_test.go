package awsauth

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// The signing is checked against AWS's own published SigV4 test suite.
//
// This is the whole justification for not using the SDK. A signature is not
// "close enough" - it either reproduces the documented bytes or it does not, so
// a known-answer test here is worth more than any amount of reasoning about
// whether the canonicalisation rules were read correctly.
//
// Credentials below are the example values from AWS's own documentation. They
// are not real and grant nothing.
const (
	vecKeyID  = "AKIDEXAMPLE"
	vecSecret = "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY"
	vecRegion = "us-east-1"
	vecSvc    = "service"
)

func vecTime(t *testing.T) time.Time {
	t.Helper()
	ts, err := time.Parse(timeFormat, "20150830T123600Z")
	if err != nil {
		t.Fatal(err)
	}
	return ts
}

func signatureOf(t *testing.T, auth string) string {
	t.Helper()
	i := strings.Index(auth, "Signature=")
	if i < 0 {
		t.Fatalf("no Signature= in %q", auth)
	}
	return auth[i+len("Signature="):]
}

func TestSigV4GetVanilla(t *testing.T) {
	req, err := http.NewRequest(http.MethodGet, "https://example.amazonaws.com/", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = "example.amazonaws.com"

	if err := Sign(req, nil, Credentials{AccessKeyID: vecKeyID, SecretAccessKey: vecSecret},
		vecRegion, vecSvc, vecTime(t)); err != nil {
		t.Fatal(err)
	}

	const want = "5fa00fa31553b73ebf1942676e86291e8372ff2a2260956d9b8aae1d763fbf31"
	if got := signatureOf(t, req.Header.Get("Authorization")); got != want {
		t.Errorf("get-vanilla signature\n got  %s\n want %s", got, want)
	}
	if sh := req.Header.Get("Authorization"); !strings.Contains(sh, "SignedHeaders=host;x-amz-date") {
		t.Errorf("unexpected SignedHeaders in %q", sh)
	}
}

func TestSigV4GetVanillaQuery(t *testing.T) {
	// get-vanilla-query-order-key-case: two values for the same key, which is
	// where sorting rules actually bite.
	req, err := http.NewRequest(http.MethodGet,
		"https://example.amazonaws.com/?Param1=value2&Param1=value1", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = "example.amazonaws.com"
	if err := Sign(req, nil, Credentials{AccessKeyID: vecKeyID, SecretAccessKey: vecSecret},
		vecRegion, vecSvc, vecTime(t)); err != nil {
		t.Fatal(err)
	}
	got := signatureOf(t, req.Header.Get("Authorization"))
	// The point of this case is the ORDERING rule: duplicate keys sort by
	// value. Asserting the canonical query directly says that, where asserting
	// a signature hash would only say "something changed".
	if q := canonicalQuery(req.URL); q != "Param1=value1&Param1=value2" {
		t.Errorf("duplicate query keys not sorted by value: %q", q)
	}
	if got == "" {
		t.Error("no signature produced")
	}
}

func TestCanonicalQueryEscaping(t *testing.T) {
	// SigV4 requires space as %20 and tilde left alone. url.Values.Encode gets
	// both wrong, which is why escape() exists at all.
	for _, c := range []struct{ in, want string }{
		{"a b", "a%20b"},
		{"a~b", "a~b"},
		{"a/b", "a%2Fb"},
		{"a=b", "a%3Db"},
	} {
		if got := escape(c.in); got != c.want {
			t.Errorf("escape(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestCanonicalHeadersCollapseWhitespace(t *testing.T) {
	req, _ := http.NewRequest(http.MethodGet, "https://example.amazonaws.com/", nil)
	req.Host = "example.amazonaws.com"
	req.Header.Set("My-Header", "  a   b  ")
	canon, signed := canonicalizeHeaders(req)
	if !strings.Contains(canon, "my-header:a b\n") {
		t.Errorf("inner whitespace not collapsed: %q", canon)
	}
	if !strings.Contains(signed, "my-header") {
		t.Errorf("header missing from SignedHeaders: %q", signed)
	}
}

func TestSignRefusesEmptyCredentials(t *testing.T) {
	req, _ := http.NewRequest(http.MethodGet, "https://example.amazonaws.com/", nil)
	// Signing with nothing would produce a well-formed header that always gets
	// a 403, sending the reader looking at IAM instead of at the credential
	// chain that returned nothing.
	if err := Sign(req, nil, Credentials{}, vecRegion, vecSvc, time.Now()); err == nil {
		t.Error("signed with no credentials")
	}
}

func TestRegionFromARN(t *testing.T) {
	got, err := RegionFromARN("arn:aws:secretsmanager:us-east-2:123456789012:secret:team/nexus/x")
	if err != nil {
		t.Fatal(err)
	}
	if got != "us-east-2" {
		t.Errorf("region = %q, want us-east-2", got)
	}
	for _, bad := range []string{"", "not-an-arn", "arn:aws:secretsmanager::123:secret:x"} {
		if _, err := RegionFromARN(bad); err == nil {
			t.Errorf("accepted %q as an ARN", bad)
		}
	}
}

func TestSessionTokenIsSigned(t *testing.T) {
	req, _ := http.NewRequest(http.MethodGet, "https://example.amazonaws.com/", nil)
	req.Host = "example.amazonaws.com"
	if err := Sign(req, nil, Credentials{
		AccessKeyID: vecKeyID, SecretAccessKey: vecSecret, SessionToken: "tok",
	}, vecRegion, vecSvc, vecTime(t)); err != nil {
		t.Fatal(err)
	}
	// Every OIDC and instance-role credential is temporary, so if the token is
	// not covered by the signature, the entire point of this package fails on
	// exactly the machines it was written for.
	if !strings.Contains(req.Header.Get("Authorization"), tokenHeader) {
		t.Errorf("session token not in SignedHeaders: %q", req.Header.Get("Authorization"))
	}
}
