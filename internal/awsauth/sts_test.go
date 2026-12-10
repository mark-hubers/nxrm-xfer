package awsauth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// STS response parsing, in both encodings.
//
// THIS IS THE PATH THAT CANNOT BE TESTED LIVE
//
// The web-identity exchange needs a real federated identity, so it never ran
// during development - and it carried a bug the whole time: the request set
// Accept: application/json and the response was parsed with xml.Unmarshal. STS
// honours the header, so it returned JSON, the XML parser could not read it,
// and every OIDC login would have failed at the parse step.
//
// An external review found it by reading. These tests exist so it cannot come
// back, and so a future change to the Accept header cannot silently break the
// other encoding.

const stsXML = `<AssumeRoleWithWebIdentityResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/">
  <AssumeRoleWithWebIdentityResult>
    <Credentials>
      <AccessKeyId>ASIAXMLEXAMPLE</AccessKeyId>
      <SecretAccessKey>xmlsecret</SecretAccessKey>
      <SessionToken>xmltoken</SessionToken>
      <Expiration>2026-08-24T12:00:00Z</Expiration>
    </Credentials>
  </AssumeRoleWithWebIdentityResult>
</AssumeRoleWithWebIdentityResponse>`

const stsJSON = `{
  "AssumeRoleWithWebIdentityResponse": {
    "AssumeRoleWithWebIdentityResult": {
      "Credentials": {
        "AccessKeyId": "ASIAJSONEXAMPLE",
        "SecretAccessKey": "jsonsecret",
        "SessionToken": "jsontoken",
        "Expiration": 1756036800
      }
    }
  }
}`

func TestSTSResponseParsesAsXML(t *testing.T) {
	got, err := parseAssumeRoleResponse([]byte(stsXML))
	if err != nil {
		t.Fatalf("XML response rejected: %v", err)
	}
	if got.AccessKeyID != "ASIAXMLEXAMPLE" || got.SessionToken != "xmltoken" {
		t.Errorf("wrong credentials from XML: %+v", got)
	}
}

func TestSTSResponseParsesAsJSON(t *testing.T) {
	// The shape STS actually returns when Accept: application/json is set,
	// which is what this code asks for.
	got, err := parseAssumeRoleResponse([]byte(stsJSON))
	if err != nil {
		t.Fatalf("JSON response rejected - this was the bug: %v", err)
	}
	if got.AccessKeyID != "ASIAJSONEXAMPLE" || got.SessionToken != "jsontoken" {
		t.Errorf("wrong credentials from JSON: %+v", got)
	}
}

func TestSTSResponseWithLeadingWhitespace(t *testing.T) {
	// The encoding is chosen by looking at the first byte, so whitespace in
	// front of the body must not send JSON down the XML path.
	for name, body := range map[string]string{
		"json": "\n\t  " + stsJSON,
		"xml":  "\n\t  " + stsXML,
	} {
		if _, err := parseAssumeRoleResponse([]byte(body)); err != nil {
			t.Errorf("%s with leading whitespace was rejected: %v", name, err)
		}
	}
}

func TestSTSEmptyAndMalformedResponses(t *testing.T) {
	for name, body := range map[string]string{
		"empty":            "",
		"whitespace only":  "   \n ",
		"truncated json":   `{"AssumeRoleWithWebIdentityResponse":`,
		"truncated xml":    `<AssumeRoleWithWebIdentityResponse>`,
		"json, no creds":   `{"AssumeRoleWithWebIdentityResponse":{}}`,
		"xml, no creds":    `<AssumeRoleWithWebIdentityResponse></AssumeRoleWithWebIdentityResponse>`,
		"an error payload": `{"Error":{"Code":"AccessDenied"}}`,
	} {
		if _, err := parseAssumeRoleResponse([]byte(body)); err == nil {
			t.Errorf("%s: accepted a response carrying no usable credentials", name)
		}
	}
}

// The error message must say WHICH encoding failed, or the reader cannot tell a
// content-type problem from a genuine parse failure.
func TestSTSParseErrorNamesTheEncoding(t *testing.T) {
	_, err := parseAssumeRoleResponse([]byte(`{"broken":`))
	if err == nil {
		t.Fatal("no error")
	}
	if !strings.Contains(err.Error(), "JSON") {
		t.Errorf("error does not name the encoding: %v", err)
	}
}

// End to end through fromWebIdentity, with the JSON the header asks for.
func TestWebIdentityExchangeAcceptsWhatItAsksFor(t *testing.T) {
	clearAWSEnv(t)
	f := t.TempDir() + "/token"
	if err := os.WriteFile(f, []byte("a.b.c"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AWS_WEB_IDENTITY_TOKEN_FILE", f)
	t.Setenv("AWS_ROLE_ARN", "arn:aws:iam::1:role/r")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Answer in the encoding the client asked for, as STS does.
		if strings.Contains(r.Header.Get("Accept"), "json") {
			w.Header().Set("Content-Type", "application/json")
			if _, err := w.Write([]byte(stsJSON)); err != nil {
				t.Errorf("write: %v", err)
			}
			return
		}
		w.Header().Set("Content-Type", "text/xml")
		if _, err := w.Write([]byte(stsXML)); err != nil {
			t.Errorf("write: %v", err)
		}
	}))
	defer srv.Close()

	old := stsEndpoint
	stsEndpoint = srv.URL + "/"
	defer func() { stsEndpoint = old }()

	c, err, tried := fromWebIdentity(context.Background(), srv.Client())
	if !tried {
		t.Fatal("web identity was configured but not attempted")
	}
	if err != nil {
		t.Fatalf("the exchange failed: %v", err)
	}
	if c.AccessKeyID == "" {
		t.Error("no credentials returned")
	}
	if !strings.Contains(c.Source, "OIDC") {
		t.Errorf("Source does not record the OIDC origin: %q", c.Source)
	}
}
