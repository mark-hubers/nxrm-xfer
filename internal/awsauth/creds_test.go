package awsauth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// clearAWSEnv makes the chain deterministic. Without it these tests pass or
// fail depending on whether the machine running them happens to have AWS
// variables exported, which is the worst kind of test.
func clearAWSEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{
		"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN",
		"AWS_WEB_IDENTITY_TOKEN_FILE", "AWS_ROLE_ARN", "AWS_ROLE_SESSION_NAME",
		"AWS_REGION",
		"AWS_CONTAINER_CREDENTIALS_FULL_URI", "AWS_CONTAINER_CREDENTIALS_RELATIVE_URI",
		"AWS_CONTAINER_AUTHORIZATION_TOKEN", "AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE",
	} {
		t.Setenv(k, "")
		_ = os.Unsetenv(k)
	}
}

func TestEnvironmentCredentialsWinFirst(t *testing.T) {
	clearAWSEnv(t)
	t.Setenv("AWS_ACCESS_KEY_ID", "AKIA_ENV")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "sec")
	t.Setenv("AWS_SESSION_TOKEN", "tok")

	c, err := FindCredentials(context.Background(), http.DefaultClient)
	if err != nil {
		t.Fatal(err)
	}
	if c.AccessKeyID != "AKIA_ENV" || c.SessionToken != "tok" {
		t.Errorf("wrong credentials: %+v", c)
	}
	// Source is reported to the user in debug. Two machines behaving
	// differently is almost always a different source, so it has to be right.
	if c.Source != "environment" {
		t.Errorf("Source = %q", c.Source)
	}
}

func TestPartialEnvironmentIsNotUsed(t *testing.T) {
	clearAWSEnv(t)
	// A key with no secret is a half-configured box. Treating it as usable
	// produces a signature that cannot verify, and a 403 that looks like a
	// permissions problem rather than a missing variable.
	t.Setenv("AWS_ACCESS_KEY_ID", "AKIA_ENV")
	if c, ok := fromEnvironment(); ok {
		t.Errorf("accepted a key with no secret: %+v", c)
	}
}

func TestIMDSSuppliesRoleCredentials(t *testing.T) {
	clearAWSEnv(t)
	// ENFORCED like the real thing, not merely recorded. The old fake noted
	// the token on the role listing and never looked at it on the credential
	// fetch, so code that sent it on one request and forgot the other passed.
	// Real IMDSv2 answers 401 to any metadata request without the token.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut && r.URL.Path == "/latest/api/token" {
			// Real IMDSv2 refuses a token request without a TTL. Handing the
			// token out unconditionally meant code that dropped the header
			// still passed.
			if r.Header.Get("x-aws-ec2-metadata-token-ttl-seconds") == "" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if _, err := w.Write([]byte("TOKEN123")); err != nil {
				t.Errorf("write: %v", err)
			}
			return
		}
		if r.Header.Get("x-aws-ec2-metadata-token") != "TOKEN123" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/latest/meta-data/iam/security-credentials/":
			if _, err := w.Write([]byte("nexus-role")); err != nil {
				t.Errorf("write: %v", err)
			}
		case "/latest/meta-data/iam/security-credentials/nexus-role":
			if _, err := w.Write([]byte(`{"AccessKeyId":"AKIA_IMDS","SecretAccessKey":"s","Token":"t"}`)); err != nil {
				t.Errorf("write: %v", err)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	old := imdsBase
	imdsBase = srv.URL
	defer func() { imdsBase = old }()

	c, err := FindCredentials(context.Background(), srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	if c.AccessKeyID != "AKIA_IMDS" {
		t.Errorf("wrong key: %+v", c)
	}
	// IMDSv2 discipline is enforced by the FAKE now, not asserted here: every
	// metadata request without the token gets a 401, exactly like real IMDS.
	// If the token is not presented, an SSRF bug on the instance is enough to
	// lift the role, which is the entire reason v2 exists.
	if !strings.Contains(c.Source, "nexus-role") {
		t.Errorf("Source does not name the role: %q", c.Source)
	}
}

func TestContainerEndpointSuppliesRoleCredentials(t *testing.T) {
	clearAWSEnv(t)
	// The CodeBuild shape: a full URI, no authorization token. This is the
	// environment the build system's GitHub Actions runners actually are, and
	// before fromContainerCreds existed the chain fell through to IMDS - which
	// does not exist there - and reported no credentials at all.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := w.Write([]byte(`{"AccessKeyId":"AKIA_CONTAINER","SecretAccessKey":"s","Token":"t"}`)); err != nil {
			t.Errorf("write: %v", err)
		}
	}))
	defer srv.Close()
	t.Setenv("AWS_CONTAINER_CREDENTIALS_FULL_URI", srv.URL)

	c, err := FindCredentials(context.Background(), srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	if c.AccessKeyID != "AKIA_CONTAINER" || c.SessionToken != "t" {
		t.Errorf("wrong credentials: %+v", c)
	}
	if !strings.Contains(c.Source, "container") {
		t.Errorf("Source does not say where the credential came from: %q", c.Source)
	}
}

func TestContainerRelativeURIJoinsTheFixedAddress(t *testing.T) {
	clearAWSEnv(t)
	// The ECS shape: a relative path joined onto the link-local address. The
	// fake stands in for that address and checks the path arrives intact.
	const path = "/v2/credentials/uuid-here"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != path {
			http.NotFound(w, r)
			return
		}
		if _, err := w.Write([]byte(`{"AccessKeyId":"AKIA_REL","SecretAccessKey":"s","Token":"t"}`)); err != nil {
			t.Errorf("write: %v", err)
		}
	}))
	defer srv.Close()

	old := containerCredsBase
	containerCredsBase = srv.URL
	defer func() { containerCredsBase = old }()
	t.Setenv("AWS_CONTAINER_CREDENTIALS_RELATIVE_URI", path)

	c, err := FindCredentials(context.Background(), srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	if c.AccessKeyID != "AKIA_REL" {
		t.Errorf("wrong credentials: %+v", c)
	}
}

func TestContainerAuthorizationTokenIsEnforced(t *testing.T) {
	clearAWSEnv(t)
	// ENFORCED like the real thing, same discipline as the IMDS fake: when the
	// environment announces a token, an endpoint that requires it refuses a
	// request without it. A fake that ignored the header would pass code that
	// never sent it.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer expected" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if _, err := w.Write([]byte(`{"AccessKeyId":"AKIA_TOK","SecretAccessKey":"s","Token":"t"}`)); err != nil {
			t.Errorf("write: %v", err)
		}
	}))
	defer srv.Close()
	t.Setenv("AWS_CONTAINER_CREDENTIALS_FULL_URI", srv.URL)
	t.Setenv("AWS_CONTAINER_AUTHORIZATION_TOKEN", "Bearer expected")

	c, err := FindCredentials(context.Background(), srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	if c.AccessKeyID != "AKIA_TOK" {
		t.Errorf("wrong credentials: %+v", c)
	}
}

func TestContainerEndpointRefusesRemotePlainHTTP(t *testing.T) {
	clearAWSEnv(t)
	// The request to this endpoint can carry the authorization token, so a
	// poisoned FULL_URI pointing at an attacker's host would hand it over.
	// The SDKs refuse plain http to anything but loopback and link-local;
	// so does this chain. Found by an external review, 2026-08-26.
	t.Setenv("AWS_CONTAINER_CREDENTIALS_FULL_URI", "http://attacker.example/creds")
	t.Setenv("AWS_CONTAINER_AUTHORIZATION_TOKEN", "Bearer secret")

	_, err := FindCredentials(context.Background(), http.DefaultClient)
	if err == nil {
		t.Fatal("a remote plain-http credentials endpoint was accepted")
	}
	if !strings.Contains(err.Error(), "loopback") {
		t.Errorf("the refusal does not explain the rule: %v", err)
	}
}

func TestContainerEndpointAllowsTheRealShapes(t *testing.T) {
	// The positive control: every shape AWS actually uses must pass the
	// guard, or the guard is a lockout wearing a security costume.
	for _, u := range []string{
		"http://169.254.170.2/v2/credentials/x", // ECS / CodeBuild
		"http://127.0.0.1:8021/creds",           // local dev proxies
		"http://localhost:8021/creds",
		"https://mgmt.example.com/creds", // https may go anywhere
	} {
		if err := checkContainerEndpoint(u); err != nil {
			t.Errorf("a legitimate endpoint shape was refused: %q: %v", u, err)
		}
	}
	if err := checkContainerEndpoint("http://user:pw@169.254.170.2/x"); err == nil {
		t.Error("userinfo in the endpoint was accepted")
	}
}

func TestContainerFailureIsReportedNotSkipped(t *testing.T) {
	clearAWSEnv(t)
	// The endpoint being announced means this IS the box's credential source.
	// Falling through to IMDS on a failure would hide a real error behind
	// "no credentials found" - the same contract web identity holds.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer srv.Close()
	t.Setenv("AWS_CONTAINER_CREDENTIALS_FULL_URI", srv.URL)

	_, err := FindCredentials(context.Background(), srv.Client())
	if err == nil {
		t.Fatal("a failing container endpoint was silently skipped")
	}
	if !strings.Contains(err.Error(), "container") {
		t.Errorf("the error does not say which source failed: %v", err)
	}
}

func TestWebIdentityFailureIsReportedNotSkipped(t *testing.T) {
	clearAWSEnv(t)
	f := t.TempDir() + "/token"
	if err := os.WriteFile(f, []byte("a.b.c"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AWS_WEB_IDENTITY_TOKEN_FILE", f)
	t.Setenv("AWS_ROLE_ARN", "arn:aws:iam::1:role/r")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "AccessDenied", http.StatusForbidden)
	}))
	defer srv.Close()

	// A configured-but-failing OIDC path must be an ERROR, not a silent fall
	// through to instance metadata. Falling through would run the job as the
	// wrong identity and look like it worked.
	_, err, tried := fromWebIdentity(context.Background(), srv.Client())
	if !tried {
		t.Fatal("web identity was configured but not attempted")
	}
	if err == nil {
		t.Error("a failing STS exchange returned no error")
	}
}

func TestNoCredentialsAnywhereIsAClearError(t *testing.T) {
	clearAWSEnv(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer srv.Close()
	old := imdsBase
	imdsBase = srv.URL
	defer func() { imdsBase = old }()

	_, err := FindCredentials(context.Background(), srv.Client())
	if err == nil {
		t.Fatal("found credentials where there are none")
	}
	// The message has to say what was tried, or the reader has no idea whether
	// to export a key, mount a token, or attach a role.
	for _, want := range []string{"environment", "web identity", "instance metadata"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not mention %q: %v", want, err)
		}
	}
}

// THE IMDS FAILURE MUST REACH THE READER.
//
// It used to be discarded, so every credential failure on an EC2 box produced
// the same generic "no AWS credentials found" - identical whether IMDSv2 was
// disabled, the hop limit was too low for a container to reach it, the instance
// had no role attached, or the service simply timed out. Four different fixes
// behind one message, on the machine where this is most likely to BE the
// problem.
func TestTheIMDSFailureIsReportedNotSwallowed(t *testing.T) {
	// A metadata service that refuses the IMDSv2 token, which is what a
	// disabled-IMDSv2 or hop-limit-blocked instance looks like from here.
	srv := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "im-a-teapot-not-a-metadata-service", http.StatusTeapot)
		}))
	defer srv.Close()

	old := imdsBase
	imdsBase = srv.URL
	defer func() { imdsBase = old }()

	// Nothing else must answer, or this tests the wrong branch.
	for _, k := range []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY",
		"AWS_WEB_IDENTITY_TOKEN_FILE", "AWS_ROLE_ARN",
		"AWS_CONTAINER_CREDENTIALS_FULL_URI",
		"AWS_CONTAINER_CREDENTIALS_RELATIVE_URI"} {
		t.Setenv(k, "")
	}

	_, err := FindCredentials(context.Background(), srv.Client())
	if err == nil {
		t.Fatal("a dead metadata service produced credentials")
	}

	// The generic advice stays - on a laptop with no IMDS at all it is the
	// useful part, and a bare connection-refused would be worse than before.
	if !strings.Contains(err.Error(), "no AWS credentials found") {
		t.Errorf("the general advice was lost:\n%v", err)
	}
	// And the specific cause is now carried alongside it.
	if !strings.Contains(err.Error(), "instance-metadata attempt said") {
		t.Errorf("the IMDS error was swallowed - every EC2 failure still looks "+
			"identical:\n%v", err)
	}
	if !strings.Contains(err.Error(), "418") {
		t.Errorf("the message does not carry what the service actually said:\n%v", err)
	}
}
