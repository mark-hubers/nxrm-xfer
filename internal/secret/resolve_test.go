package secret

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func testResolver(t *testing.T) *Resolver {
	t.Helper()
	return &Resolver{HTTP: http.DefaultClient, Now: time.Unix(0, 0).UTC()}
}

func TestLiteralUsernameAndPassword(t *testing.T) {
	r := testResolver(t)
	got, err := r.Resolve(context.Background(), "upload-team-allrepo", "pw")
	if err != nil {
		t.Fatal(err)
	}
	if got.User != "upload-team-allrepo" || got.Pass != "pw" {
		t.Errorf("wrong result: %+v", got)
	}
}

func TestMissingHalvesAreRefused(t *testing.T) {
	r := testResolver(t)
	for _, c := range []struct{ user, pass, why string }{
		{"", "pw", "no username"},
		{"user", "", "no password"},
	} {
		if _, err := r.Resolve(context.Background(), c.user, c.pass); err == nil {
			t.Errorf("accepted %s", c.why)
		}
	}
}

func TestOnePasswordReferenceDerivesUsername(t *testing.T) {
	r := testResolver(t)
	var sawRef, sawAccount string
	r.OnePasswordAccount = "https://example.1password.com"
	r.runOP = func(_ context.Context, account, ref string) (string, error) {
		sawAccount, sawRef = account, ref
		return "  the-password\n", nil
	}

	const ref = "op://team_automation/nexus/upload-team-allrepo"
	got, err := r.Resolve(context.Background(), ref, "")
	if err != nil {
		t.Fatal(err)
	}
	// The username is the text after the last slash. This is how the PowerShell
	// tools do it, so every reference already written depends on it.
	if got.User != "upload-team-allrepo" {
		t.Errorf("username = %q", got.User)
	}
	if got.Pass != "the-password" {
		t.Errorf("password not trimmed: %q", got.Pass)
	}
	if sawRef != ref || sawAccount != "https://example.1password.com" {
		t.Errorf("op called with account=%q ref=%q", sawAccount, sawRef)
	}
	// The reference is safe to print; the value is not.
	if strings.Contains(got.Source, "the-password") {
		t.Error("the password leaked into Source, which is printed in debug")
	}
}

func TestOnePasswordEmptyResultIsAnError(t *testing.T) {
	r := testResolver(t)
	r.runOP = func(context.Context, string, string) (string, error) { return "  \n", nil }
	// An empty value would otherwise be sent to Nexus as a blank password and
	// come back as a 401, sending the reader to look at the wrong system.
	if _, err := r.Resolve(context.Background(), "op://a/b/c", ""); err == nil {
		t.Error("accepted an empty 1Password result")
	}
}

func TestPasswordAlongsideAReferenceIsRefused(t *testing.T) {
	r := testResolver(t)
	r.runOP = func(context.Context, string, string) (string, error) { return "x", nil }
	// Ambiguity, not convenience: one of the two was going to be ignored, and
	// the caller believed in whichever one was not used.
	for _, ref := range []string{"op://a/b/c", "arn:aws:secretsmanager:us-east-2:1:secret:x"} {
		if _, err := r.Resolve(context.Background(), ref, "also-a-password"); err == nil {
			t.Errorf("accepted a password alongside %q", ref)
		}
	}
}

// fakeAWS serves both the IMDS role credential and GetSecretValue, so the ARN
// path can be exercised end to end without any real AWS access.
func fakeAWS(t *testing.T, secretJSON string, status int) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if status != http.StatusOK {
			w.WriteHeader(status)
			if _, err := w.Write([]byte(`{"__type":"AccessDeniedException","message":"denied"}`)); err != nil {
				t.Errorf("write: %v", err)
			}
			return
		}
		// Prove the request was actually signed. An unsigned request reaching a
		// real endpoint would 403, so a fake that ignores this would pass a
		// test that production fails.
		if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 ") {
			t.Errorf("request was not signed: %q", r.Header.Get("Authorization"))
		}
		if r.Header.Get("X-Amz-Target") != "secretsmanager.GetSecretValue" {
			t.Errorf("wrong target: %q", r.Header.Get("X-Amz-Target"))
		}
		out, err := json.Marshal(map[string]string{"Name": "team/nexus/x", "SecretString": secretJSON})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(out); err != nil {
			t.Errorf("write: %v", err)
		}
	}))
}

func TestSecretsManagerSuppliesBothFields(t *testing.T) {
	t.Setenv("AWS_ACCESS_KEY_ID", "AKIA")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "sec")

	srv := fakeAWS(t, `{"id":"upload-team-allrepo","pw":"from-aws"}`, http.StatusOK)
	defer srv.Close()

	r := testResolver(t)
	r.HTTP = srv.Client()
	r.endpointOverride = srv.URL

	got, err := r.Resolve(context.Background(), "arn:aws:secretsmanager:us-east-2:1:secret:team/nexus/x", "")
	if err != nil {
		t.Fatal(err)
	}
	// BOTH fields come from the secret. That is what lets a service account be
	// rotated without touching any caller.
	if got.User != "upload-team-allrepo" || got.Pass != "from-aws" {
		t.Errorf("wrong result: %+v", got)
	}
	if !strings.Contains(got.Source, "environment") {
		t.Errorf("Source does not record where the AWS credentials came from: %q", got.Source)
	}
}

func TestSecretsManagerErrorNamesTheCause(t *testing.T) {
	t.Setenv("AWS_ACCESS_KEY_ID", "AKIA")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "sec")

	srv := fakeAWS(t, "", http.StatusForbidden)
	defer srv.Close()

	r := testResolver(t)
	r.HTTP = srv.Client()
	r.endpointOverride = srv.URL

	_, err := r.Resolve(context.Background(), "arn:aws:secretsmanager:us-east-2:1:secret:x", "")
	if err == nil {
		t.Fatal("no error on a 403")
	}
	// AccessDenied and NotFound need completely different fixes.
	if !strings.Contains(err.Error(), "AccessDeniedException") {
		t.Errorf("error does not name the AWS fault: %v", err)
	}
}

func TestSecretWithWrongShapeIsNamed(t *testing.T) {
	t.Setenv("AWS_ACCESS_KEY_ID", "AKIA")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "sec")

	// A shape with no recognised pair. username/password IS supported now, so
	// using it here would assert a limitation that no longer exists.
	srv := fakeAWS(t, `{"clientId":"u","clientSecret":"p"}`, http.StatusOK)
	defer srv.Close()

	r := testResolver(t)
	r.HTTP = srv.Client()
	r.endpointOverride = srv.URL

	// A secret stored with different key names parses fine and yields empty
	// strings. Without this check that surfaces as a Nexus 401 much later.
	_, err := r.Resolve(context.Background(), "arn:aws:secretsmanager:us-east-2:1:secret:x", "")
	if err == nil {
		t.Fatal("accepted a secret with no id/pw fields")
	}
	if !strings.Contains(err.Error(), "clientId") {
		t.Errorf("error does not list the fields the secret actually has: %v", err)
	}
}
