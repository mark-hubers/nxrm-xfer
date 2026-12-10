package awsauth

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type refuseAll struct{ t *testing.T }

func (r refuseAll) RoundTrip(req *http.Request) (*http.Response, error) {
	r.t.Errorf("a request was sent to %s", req.URL.Host)
	return nil, http.ErrUseLastResponse
}

// A region goes into a host name. One that is not a region must be refused
// before anything is sent: the request carries a token or a signed key id.
func TestARegionThatIsNotARegionSendsNothing(t *testing.T) {
	const bad = "evil.example/x#"
	hc := &http.Client{Transport: refuseAll{t}}

	if _, err := RegionFromARN("arn:aws:secretsmanager:" + bad + ":123456789012:secret:n"); err == nil {
		t.Errorf("RegionFromARN accepted region %q", bad)
	}
	if _, err := GetSecret(context.Background(), hc, Credentials{}, bad, "n", "", time.Now()); err == nil {
		t.Errorf("GetSecret accepted region %q", bad)
	}

	tok := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tok, []byte("t"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AWS_WEB_IDENTITY_TOKEN_FILE", tok)
	t.Setenv("AWS_ROLE_ARN", "arn:aws:iam::123456789012:role/r")
	t.Setenv("AWS_REGION", bad)
	t.Setenv("AWS_DEFAULT_REGION", bad)
	if _, err, tried := fromWebIdentity(context.Background(), hc); err == nil || !tried {
		t.Errorf("web identity accepted region %q (err=%v tried=%v)", bad, err, tried)
	}
}

// The relative URI is added to a fixed address. Without a leading slash it
// can name another host, and the request carries the authorization token.
func TestContainerRelativeURIMustBeAPath(t *testing.T) {
	t.Setenv("AWS_CONTAINER_CREDENTIALS_FULL_URI", "")
	t.Setenv("AWS_CONTAINER_CREDENTIALS_RELATIVE_URI", "@evil.example/creds")
	t.Setenv("AWS_CONTAINER_AUTHORIZATION_TOKEN", "secret-token")
	_, err, tried := fromContainerCreds(context.Background(), &http.Client{Transport: refuseAll{t}})
	if err == nil || !tried || !strings.Contains(err.Error(), "RELATIVE_URI") {
		t.Errorf("got err=%v tried=%v, want a refusal that names RELATIVE_URI", err, tried)
	}
}
