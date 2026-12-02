package integrations

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
)

// APIClient calls the JSON API of a service a plugin connects, such as a
// GitLab or Gitea instance, as the plugins' request helpers do.
type APIClient struct {
	HTTP *http.Client

	// Service names the service in errors, such as "GitLab".
	Service string
}

// Get calls base+path as the token and decodes the response into out. It
// returns the response's headers. A response that is not a success fails
// without its body, which may hold secrets.
func (c APIClient) Get(ctx context.Context, base, path, token string, out any) (http.Header, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil, fmt.Errorf("Error while requesting %s from %s; status: %d", path, c.Service, res.StatusCode)
	}
	return res.Header, json.NewDecoder(io.LimitReader(res.Body, 10<<20)).Decode(out)
}

// RequestToken posts body as JSON to an OAuth token endpoint and reads the
// token it answers with.
func (c APIClient) RequestToken(ctx context.Context, url string, body map[string]string) (*TokenResponse, error) {
	raw, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	res, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Error while requesting access token from %s; status: %d", c.Service, res.StatusCode)
	}
	var token TokenResponse
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&token); err != nil {
		return nil, err
	}

	// AccessTokenResponseSchema requires a token: an answer without one
	// would otherwise clear the stored token.
	if token.AccessToken == "" {
		return nil, fmt.Errorf("Error while requesting access token from %s; no access token in the response", c.Service)
	}
	return &token, nil
}
