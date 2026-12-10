package awsauth

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// FindCredentials walks the standard AWS credential chain and returns the first
// source that yields something usable.
//
// # THE ORDER IS THE POINT
//
// Each step matches one of the places these tools actually run, and the order
// puts the explicit ones first so a person can always override what a machine
// would have chosen for itself:
//
//  1. environment      - a GitHub Actions job after configure-aws-credentials
//     (OIDC), or anyone exporting keys by hand
//  2. web identity     - OIDC directly: EKS, or a runner given a token file
//  3. container role   - ECS, Fargate, and CodeBuild, including CodeBuild-
//     hosted GitHub Actions runners. No IMDS exists there
//  4. instance metadata- an EC2 instance or self-hosted runner with a role
//
// Steps 2-4 are the reason this matters. On a box with a role there is no
// password anywhere: the caller says WHICH secret to read, and the role decides
// whether that is allowed. Nothing secret is passed in, stored, or rotated.
func FindCredentials(ctx context.Context, hc *http.Client) (Credentials, error) {
	if c, ok := fromEnvironment(); ok {
		return c, nil
	}
	if c, err, tried := fromWebIdentity(ctx, hc); tried {
		if err != nil {
			return Credentials{}, fmt.Errorf("web identity token was present but failed: %w", err)
		}
		return c, nil
	}
	if c, err, tried := fromContainerCreds(ctx, hc); tried {
		if err != nil {
			return Credentials{}, fmt.Errorf("container credentials endpoint was announced but failed: %w", err)
		}
		return c, nil
	}
	c, imdsErr := fromIMDS(ctx, hc)
	if imdsErr == nil {
		return c, nil
	}

	// THE IMDS ERROR IS CARRIED, NOT DROPPED.
	//
	// It used to be discarded, so every failure on an EC2 box produced the same
	// generic "no AWS credentials found" - identical whether IMDSv2 was
	// disabled, the hop limit was too low for a container, the instance had no
	// role attached, or the metadata service simply timed out. Four different
	// fixes behind one message, on the machine where this is most likely to be
	// the actual problem.
	//
	// Appended rather than returned alone: on a laptop with no IMDS at all the
	// generic advice is still the useful part, and a raw connection-refused
	// would be worse than what was there before.
	return Credentials{}, fmt.Errorf(
		"no AWS credentials found.\n"+
			"            Tried: environment, web identity token file, container endpoint, instance metadata.\n"+
			"            On a laptop, export AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY,\n"+
			"            or use a 1Password reference instead of an ARN.\n"+
			"            The instance-metadata attempt said: %v", imdsErr)
}

func fromEnvironment() (Credentials, bool) {
	id := os.Getenv("AWS_ACCESS_KEY_ID")
	sec := os.Getenv("AWS_SECRET_ACCESS_KEY")
	if id == "" || sec == "" {
		return Credentials{}, false
	}
	return Credentials{
		AccessKeyID:     id,
		SecretAccessKey: sec,
		SessionToken:    os.Getenv("AWS_SESSION_TOKEN"),
		Source:          "environment",
	}, true
}

// fromWebIdentity exchanges an OIDC token for temporary credentials.
//
// The third return says whether this path was ATTEMPTED. Without it a missing
// token file and a failed exchange look the same to the caller, and those need
// opposite handling: the first should fall through to the next source, the
// second is a real error that must be reported rather than silently retried
// somewhere else.
func fromWebIdentity(ctx context.Context, hc *http.Client) (Credentials, error, bool) {
	tokenFile := os.Getenv("AWS_WEB_IDENTITY_TOKEN_FILE")
	roleARN := os.Getenv("AWS_ROLE_ARN")
	if tokenFile == "" || roleARN == "" {
		return Credentials{}, nil, false
	}
	tok, err := os.ReadFile(tokenFile)
	if err != nil {
		return Credentials{}, fmt.Errorf("reading %s: %w", tokenFile, err), true
	}
	sessionName := os.Getenv("AWS_ROLE_SESSION_NAME")
	if sessionName == "" {
		sessionName = "nxrm-xfer"
	}
	region := os.Getenv("AWS_REGION")
	if region == "" {
		region = "us-east-1"
	}

	// AssumeRoleWithWebIdentity is deliberately UNSIGNED - the token is the
	// proof of identity, so there is no chicken-and-egg problem here.
	v := url.Values{}
	v.Set("Action", "AssumeRoleWithWebIdentity")
	v.Set("Version", "2011-06-15")
	v.Set("RoleArn", roleARN)
	v.Set("RoleSessionName", sessionName)
	v.Set("WebIdentityToken", strings.TrimSpace(string(tok)))

	endpoint := stsEndpoint
	if endpoint == "" {
		if err := checkRegion(region); err != nil {
			return Credentials{}, fmt.Errorf("AWS_REGION: %w", err), true
		}
		endpoint = fmt.Sprintf("https://sts.%s.amazonaws.com/", region)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(v.Encode()))
	if err != nil {
		return Credentials{}, err, true
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	resp, err := hc.Do(req)
	if err != nil {
		return Credentials{}, err, true
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return Credentials{}, err, true
	}
	if resp.StatusCode != http.StatusOK {
		return Credentials{}, fmt.Errorf("STS returned %d: %s", resp.StatusCode, truncate(string(body), 300)), true
	}

	cr, err := parseAssumeRoleResponse(body)
	if err != nil {
		return Credentials{}, err, true
	}
	return Credentials{
		AccessKeyID:     cr.AccessKeyID,
		SecretAccessKey: cr.SecretAccessKey,
		SessionToken:    cr.SessionToken,
		Source:          "web identity (OIDC)",
	}, nil, true
}

// containerCredsBase is overridable so the tests can point it at a local
// server. Like IMDS, the real endpoint is a fixed link-local address.
var containerCredsBase = "http://169.254.170.2"

// fromContainerCreds reads the task-role credential from the container
// credentials endpoint. ECS, Fargate and CodeBuild hand out their role this
// way - including CodeBuild-hosted GitHub Actions runners, which is exactly
// where the build system runs this tool. There is no IMDS in those
// environments, so before this source existed the tool stood inside AWS
// holding a perfectly good role and reported "no AWS credentials found".
//
// Same tried-bool contract as fromWebIdentity: the environment announcing
// the endpoint means this IS the box's credential source, so a failure is
// reported rather than falling through to a source that cannot work here.
func fromContainerCreds(ctx context.Context, hc *http.Client) (Credentials, error, bool) {
	endpoint := ""
	if u := os.Getenv("AWS_CONTAINER_CREDENTIALS_FULL_URI"); u != "" {
		// The SDKs refuse a plain-http full URI to anywhere but loopback or
		// link-local, and for good reason: this request can carry the
		// authorization token, so an attacker who controls the variable
		// would be handed it. Same rule here. https may go further afield -
		// the transport protects the token there.
		if err := checkContainerEndpoint(u); err != nil {
			return Credentials{}, err, true
		}
		endpoint = u
	} else if p := os.Getenv("AWS_CONTAINER_CREDENTIALS_RELATIVE_URI"); p != "" {
		if !strings.HasPrefix(p, "/") {
			return Credentials{}, fmt.Errorf(
				"AWS_CONTAINER_CREDENTIALS_RELATIVE_URI must start with /: %q", p), true
		}
		endpoint = containerCredsBase + p
	}
	if endpoint == "" {
		return Credentials{}, nil, false
	}

	// Fixed link-local address, same reasoning as the IMDS timeout: if the
	// endpoint is announced but unreachable, fail fast and say so.
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return Credentials{}, err, true
	}
	// ECS can require a bearer token on the endpoint; CodeBuild does not.
	// Sent when announced, exactly as the SDKs do.
	if tok := os.Getenv("AWS_CONTAINER_AUTHORIZATION_TOKEN"); tok != "" {
		req.Header.Set("Authorization", tok)
	} else if f := os.Getenv("AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE"); f != "" {
		b, err := os.ReadFile(f)
		if err != nil {
			return Credentials{}, fmt.Errorf("reading %s: %w", f, err), true
		}
		req.Header.Set("Authorization", strings.TrimSpace(string(b)))
	}

	resp, err := hc.Do(req)
	if err != nil {
		return Credentials{}, err, true
	}
	body, err := readAllClose(resp)
	if err != nil {
		return Credentials{}, err, true
	}
	if resp.StatusCode != http.StatusOK {
		return Credentials{}, fmt.Errorf("container credentials endpoint returned %d: %s",
			resp.StatusCode, truncate(body, 300)), true
	}

	var out struct {
		AccessKeyID     string `json:"AccessKeyId"`
		SecretAccessKey string `json:"SecretAccessKey"`
		Token           string `json:"Token"`
	}
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		return Credentials{}, fmt.Errorf("parsing container credentials: %w", err), true
	}
	if out.AccessKeyID == "" {
		return Credentials{}, fmt.Errorf("container credentials endpoint returned no access key"), true
	}
	return Credentials{
		AccessKeyID:     out.AccessKeyID,
		SecretAccessKey: out.SecretAccessKey,
		SessionToken:    out.Token,
		Source:          "container credentials (ECS/CodeBuild role)",
	}, nil, true
}

// checkContainerEndpoint refuses a full-URI credential endpoint the SDKs
// would refuse: plain http is allowed only to loopback and link-local
// addresses, where the token cannot leave the machine.
func checkContainerEndpoint(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("container credentials URI: %w", err)
	}
	if u.User != nil {
		return fmt.Errorf("container credentials URI must not carry userinfo: %q", raw)
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		host := u.Hostname()
		if host == "localhost" {
			return nil
		}
		ip := net.ParseIP(host)
		if ip != nil && (ip.IsLoopback() || ip.IsLinkLocalUnicast()) {
			return nil
		}
		return fmt.Errorf(
			"refusing plain-http container credentials endpoint %q: only loopback and link-local hosts are allowed, the request can carry the authorization token", raw)
	default:
		return fmt.Errorf("container credentials URI has unsupported scheme %q", raw)
	}
}

// imdsBase is overridable so the tests can point it at a local server. IMDS
// lives at a fixed link-local address that cannot be reached from a test.
var imdsBase = "http://169.254.169.254"

// stsEndpoint is overridable so the OIDC exchange can be tested. It is the
// one credential path that cannot be exercised without a real federated
// identity, and it carried a parse bug the whole time precisely because
// nothing could reach it.
var stsEndpoint = ""

// fromIMDS reads a role credential from instance metadata, IMDSv2 only.
//
// IMDSv1 is a plain GET with no token, which is what makes an SSRF bug on the
// instance enough to steal the role. v2 requires a PUT to obtain a token first,
// and that PUT is what an SSRF generally cannot forge. There is no v1 fallback
// here on purpose: a box that only offers v1 should be fixed, not accommodated.
func fromIMDS(ctx context.Context, hc *http.Client) (Credentials, error) {
	// Short timeout: not being on EC2 is the common case, and the whole point
	// of this step is to fail fast so the chain moves on.
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	tokReq, err := http.NewRequestWithContext(ctx, http.MethodPut, imdsBase+"/latest/api/token", nil)
	if err != nil {
		return Credentials{}, err
	}
	tokReq.Header.Set("x-aws-ec2-metadata-token-ttl-seconds", "60")
	tokResp, err := hc.Do(tokReq)
	if err != nil {
		return Credentials{}, err
	}
	token, err := readAllClose(tokResp)
	if err != nil {
		return Credentials{}, err
	}
	if tokResp.StatusCode != http.StatusOK {
		return Credentials{}, fmt.Errorf("IMDS token request returned %d", tokResp.StatusCode)
	}

	get := func(path string) (string, int, error) {
		r, err := http.NewRequestWithContext(ctx, http.MethodGet, imdsBase+path, nil)
		if err != nil {
			return "", 0, err
		}
		r.Header.Set("x-aws-ec2-metadata-token", token)
		resp, err := hc.Do(r)
		if err != nil {
			return "", 0, err
		}
		b, err := readAllClose(resp)
		return b, resp.StatusCode, err
	}

	const credPath = "/latest/meta-data/iam/security-credentials/"
	role, code, err := get(credPath)
	if err != nil {
		return Credentials{}, err
	}
	if code != http.StatusOK || strings.TrimSpace(role) == "" {
		return Credentials{}, fmt.Errorf("no role attached to this instance")
	}
	role = strings.TrimSpace(strings.Split(role, "\n")[0])

	body, code, err := get(credPath + role)
	if err != nil {
		return Credentials{}, err
	}
	if code != http.StatusOK {
		return Credentials{}, fmt.Errorf("IMDS returned %d for role %q", code, role)
	}

	var out struct {
		AccessKeyID     string `json:"AccessKeyId"`
		SecretAccessKey string `json:"SecretAccessKey"`
		Token           string `json:"Token"`
	}
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		return Credentials{}, fmt.Errorf("parsing IMDS credentials: %w", err)
	}
	if out.AccessKeyID == "" {
		return Credentials{}, fmt.Errorf("IMDS returned no access key for role %q", role)
	}
	return Credentials{
		AccessKeyID:     out.AccessKeyID,
		SecretAccessKey: out.SecretAccessKey,
		SessionToken:    out.Token,
		Source:          "instance metadata, role " + role,
	}, nil
}

func readAllClose(resp *http.Response) (string, error) {
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return string(b), err
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

// stsCredentials is what an AssumeRole response carries, in either encoding.
type stsCredentials struct {
	AccessKeyID     string
	SecretAccessKey string
	SessionToken    string
}

// parseAssumeRoleResponse reads an STS response as XML or as JSON.
//
// # WHY BOTH
//
// This code set Accept: application/json and then parsed the body with
// xml.Unmarshal. STS honours the Accept header, so it returned JSON and the XML
// parser could not read it - every OIDC login would have failed at the parse
// step, on the one credential path that cannot be exercised without a real
// federated identity.
//
// Picking one encoding and matching the header to it would fix today's bug and
// leave the same trap for whoever changes the header next. Accepting both
// removes the coupling entirely: the Query API returns XML by default and JSON
// when asked, and versions differ.
func parseAssumeRoleResponse(body []byte) (stsCredentials, error) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return stsCredentials{}, fmt.Errorf("STS returned an empty response")
	}

	if trimmed[0] == '{' {
		// The OUTER wrapper is required.
		//
		// XML gets its root element from XMLName, so the XML struct needs no
		// equivalent. JSON has no such mechanism, and omitting the outer level
		// parses cleanly into an empty struct - a silent wrong answer rather
		// than an error. Caught by a test, not by reading.
		var out struct {
			Response struct {
				Result struct {
					Credentials struct {
						AccessKeyID     string `json:"AccessKeyId"`
						SecretAccessKey string `json:"SecretAccessKey"`
						SessionToken    string `json:"SessionToken"`
					} `json:"Credentials"`
				} `json:"AssumeRoleWithWebIdentityResult"`
			} `json:"AssumeRoleWithWebIdentityResponse"`
		}
		if err := json.Unmarshal(trimmed, &out); err != nil {
			return stsCredentials{}, fmt.Errorf("parsing STS JSON response: %w", err)
		}
		c := out.Response.Result.Credentials
		if c.AccessKeyID == "" {
			return stsCredentials{}, fmt.Errorf("STS JSON response carried no credentials")
		}
		return stsCredentials(c), nil
	}

	var out struct {
		XMLName xml.Name `xml:"AssumeRoleWithWebIdentityResponse"`
		Result  struct {
			Credentials struct {
				AccessKeyID     string `xml:"AccessKeyId"`
				SecretAccessKey string `xml:"SecretAccessKey"`
				SessionToken    string `xml:"SessionToken"`
			} `xml:"Credentials"`
		} `xml:"AssumeRoleWithWebIdentityResult"`
	}
	if err := xml.Unmarshal(trimmed, &out); err != nil {
		return stsCredentials{}, fmt.Errorf("parsing STS XML response: %w", err)
	}
	c := out.Result.Credentials
	if c.AccessKeyID == "" {
		return stsCredentials{}, fmt.Errorf("STS XML response carried no credentials")
	}
	return stsCredentials(c), nil
}
