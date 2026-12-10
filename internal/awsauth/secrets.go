package awsauth

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

// secretsService is the SigV4 service name. It is not the same as the hostname
// prefix in every AWS service, so it is named rather than derived.
const secretsService = "secretsmanager"

// SecretValue is what GetSecretValue returned.
type SecretValue struct {
	Name   string
	String string
}

// GetSecret fetches one secret by ARN or name.
//
// This is the ONLY AWS API call nxrm-xfer makes, which is what keeps the hand-rolled
// signing honest: one endpoint, one shape of request, no pagination, no
// streaming.
// endpoint may be empty, in which case the real regional endpoint is used. It
// exists so the tests can drive a local server: signing and error handling are
// most of this function, and neither is worth leaving untested because the only
// way to reach them is a live AWS account.
func GetSecret(ctx context.Context, hc *http.Client, c Credentials, region, secretID, endpoint string, now time.Time) (SecretValue, error) {
	payload, err := json.Marshal(map[string]string{"SecretId": secretID})
	if err != nil {
		return SecretValue{}, err
	}

	if endpoint == "" {
		if err := checkRegion(region); err != nil {
			return SecretValue{}, err
		}
		endpoint = fmt.Sprintf("https://%s.%s.amazonaws.com/", secretsService, region)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return SecretValue{}, err
	}
	req.Header.Set("Content-Type", "application/x-amz-json-1.1")
	req.Header.Set("X-Amz-Target", "secretsmanager.GetSecretValue")

	if err := Sign(req, payload, c, region, secretsService, now); err != nil {
		return SecretValue{}, err
	}

	resp, err := hc.Do(req)
	if err != nil {
		return SecretValue{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return SecretValue{}, err
	}

	if resp.StatusCode != http.StatusOK {
		// The error body carries __type and message. Both are worth showing:
		// AccessDeniedException and ResourceNotFoundException call for
		// completely different fixes, and "it failed" does not distinguish them.
		var e struct {
			Type    string `json:"__type"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(body, &e)
		if e.Type != "" {
			return SecretValue{}, fmt.Errorf("secrets manager: %s: %s", e.Type, e.Message)
		}
		return SecretValue{}, fmt.Errorf("secrets manager returned %d: %s", resp.StatusCode, truncate(string(body), 300))
	}

	var out struct {
		Name         string `json:"Name"`
		SecretString string `json:"SecretString"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return SecretValue{}, fmt.Errorf("parsing secret: %w", err)
	}
	if out.SecretString == "" {
		// A binary secret is legitimate in AWS but useless as a Nexus password,
		// and returning empty here would surface later as a confusing 401.
		return SecretValue{}, fmt.Errorf("secret %q has no SecretString (binary secrets are not supported)", secretID)
	}
	return SecretValue{Name: out.Name, String: out.SecretString}, nil
}
