// Package awsauth signs AWS requests and finds AWS credentials.
//
// # WHY THIS IS HAND-WRITTEN AND NOT THE AWS SDK
//
// nxrm-xfer has no dependencies. That is not tidiness - it is the reason the tool is
// useful: one file you download and run, on a build box, a Windows laptop or a
// CI runner, with nothing to install first. The AWS SDK would pull in dozens of
// modules to make a single API call.
//
// What is needed here is exactly one call, GetSecretValue, so the signing is
// scoped to that: no streaming payloads, no chunked encoding, no presigning.
//
// SigV4 is fiddly but it is not vague - it is a written specification with
// published test vectors, and those vectors are in the tests. A signature is
// either byte-correct or it is rejected, so this is the rare case where a
// hand-rolled implementation cannot be subtly wrong and still appear to work.
package awsauth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

const (
	algorithm   = "AWS4-HMAC-SHA256"
	timeFormat  = "20060102T150405Z"
	dateFormat  = "20060102"
	terminator  = "aws4_request"
	tokenHeader = "x-amz-security-token"
)

// Credentials are what is needed to sign. Session is empty for long-lived keys
// and set for anything assumed - which includes every OIDC and instance-role
// case, so it is never optional in practice.
type Credentials struct {
	AccessKeyID     string
	SecretAccessKey string
	SessionToken    string
	// Source records where these came from, for the debug output. Knowing that
	// a run used instance metadata rather than the environment is usually the
	// answer when permissions behave differently between two machines.
	Source string
}

// Sign adds the Authorization header to req, in place.
//
// body must be the exact bytes that will be sent. The payload hash is part of
// the signature, so a body that changes after signing produces a signature that
// cannot be right - which is why this takes the bytes rather than a reader.
func Sign(req *http.Request, body []byte, c Credentials, region, service string, now time.Time) error {
	if c.AccessKeyID == "" || c.SecretAccessKey == "" {
		return fmt.Errorf("no AWS credentials to sign with")
	}
	now = now.UTC()
	amzDate := now.Format(timeFormat)
	scopeDate := now.Format(dateFormat)

	// Any PREVIOUS signature is removed before signing.
	//
	// Sign canonicalises every header present. Nothing signs twice today,
	// so this is latent - but the moment a retry is added around a signed
	// call, the second signature would include the first Authorization in
	// SignedHeaders and fail in a way that looks like clock skew.
	req.Header.Del("Authorization")
	req.Header.Set("x-amz-date", amzDate)
	if req.Host != "" {
		req.Header.Set("Host", req.Host)
	} else {
		req.Header.Set("Host", req.URL.Host)
	}
	if c.SessionToken != "" {
		req.Header.Set(tokenHeader, c.SessionToken)
	}

	// The payload hash goes into the canonical request but NOT into a header.
	// x-amz-content-sha256 is an S3 requirement; sending it elsewhere adds a
	// header to SignedHeaders and makes the signature untestable against the
	// published SigV4 vectors, which is the only reason hand-rolling this is
	// defensible in the first place.
	payloadHash := hashHex(body)

	canonicalHeaders, signedHeaders := canonicalizeHeaders(req)

	canonicalRequest := strings.Join([]string{
		req.Method,
		canonicalURI(req.URL),
		canonicalQuery(req.URL),
		canonicalHeaders,
		signedHeaders,
		payloadHash,
	}, "\n")

	scope := strings.Join([]string{scopeDate, region, service, terminator}, "/")
	stringToSign := strings.Join([]string{
		algorithm,
		amzDate,
		scope,
		hashHex([]byte(canonicalRequest)),
	}, "\n")

	signature := hex.EncodeToString(hmacSHA256(signingKey(c.SecretAccessKey, scopeDate, region, service), stringToSign))

	req.Header.Set("Authorization", fmt.Sprintf(
		"%s Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		algorithm, c.AccessKeyID, scope, signedHeaders, signature))
	return nil
}

// canonicalizeHeaders returns the canonical header block and the signed-header
// list. Header names lowercase, sorted, values trimmed and inner runs of spaces
// collapsed - all four rules are required, and getting any one wrong yields a
// signature mismatch with no hint as to which.
func canonicalizeHeaders(req *http.Request) (canonical, signed string) {
	names := make([]string, 0, len(req.Header))
	values := make(map[string]string, len(req.Header))
	for k, v := range req.Header {
		lk := strings.ToLower(k)
		names = append(names, lk)
		joined := make([]string, len(v))
		for i, s := range v {
			joined[i] = strings.Join(strings.Fields(s), " ")
		}
		values[lk] = strings.Join(joined, ",")
	}
	sort.Strings(names)

	b := &strings.Builder{}
	for _, n := range names {
		b.WriteString(n)
		b.WriteString(":")
		b.WriteString(values[n])
		b.WriteString("\n")
	}
	return b.String(), strings.Join(names, ";")
}

// canonicalURI escapes each path segment. An empty path is "/" - not "", which
// is a distinct and wrong canonical request.
func canonicalURI(u *url.URL) string {
	p := u.EscapedPath()
	if p == "" {
		return "/"
	}
	return p
}

// canonicalQuery sorts by key and escapes with the strict rules: space as %20,
// not "+", and tilde left alone. url.Values.Encode does not do this, so it
// cannot be used here.
func canonicalQuery(u *url.URL) string {
	q := u.Query()
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		vs := append([]string(nil), q[k]...)
		sort.Strings(vs)
		for _, v := range vs {
			parts = append(parts, escape(k)+"="+escape(v))
		}
	}
	return strings.Join(parts, "&")
}

// escape implements RFC 3986 unreserved-character escaping, which is what SigV4
// requires and what url.QueryEscape does not do.
func escape(s string) string {
	const unreserved = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_.~"
	b := &strings.Builder{}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if strings.IndexByte(unreserved, c) >= 0 {
			b.WriteByte(c)
			continue
		}
		fmt.Fprintf(b, "%%%02X", c)
	}
	return b.String()
}

func signingKey(secret, date, region, service string) []byte {
	k := hmacSHA256([]byte("AWS4"+secret), date)
	k = hmacSHA256(k, region)
	k = hmacSHA256(k, service)
	return hmacSHA256(k, terminator)
}

func hmacSHA256(key []byte, data string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(data))
	return h.Sum(nil)
}

func hashHex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// RegionFromARN pulls the region out of a Secrets Manager ARN.
//
//	arn:aws:secretsmanager:us-east-2:123456789012:secret:name
//	                       ^^^^^^^^^ field 3
//
// Taken from the PowerShell, which does the same thing with Split(':')[3]. It
// means the caller never has to say the region twice - the ARN already knows.
func RegionFromARN(arn string) (string, error) {
	parts := strings.Split(arn, ":")
	if len(parts) < 6 || parts[0] != "arn" {
		return "", fmt.Errorf("not an ARN: %q", arn)
	}
	if parts[3] == "" {
		return "", fmt.Errorf("ARN has no region: %q", arn)
	}
	if err := checkRegion(parts[3]); err != nil {
		return "", err
	}
	return parts[3], nil
}

// checkRegion refuses anything that is not shaped like a region. A region
// becomes part of a host name, so a slash or a dot in one picks the host.
func checkRegion(region string) error {
	if region == "" {
		return fmt.Errorf("no AWS region")
	}
	for _, r := range region {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
			return fmt.Errorf("%q is not an AWS region", region)
		}
	}
	return nil
}
