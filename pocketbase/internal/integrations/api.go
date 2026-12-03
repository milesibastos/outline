package integrations

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
)

// APIClient calls the JSON API of a service a plugin connects, such as a
// GitLab or Gitea instance, as the plugins' request helpers do.
type APIClient struct {
	HTTP *http.Client

	// Service names the service in errors, such as "GitLab".
	Service string
}

// StatusError is the answer of a service that was not a success.
type StatusError struct {
	Service, Path string
	Status        int
}

// Transient reports whether the service failed rather than refused the
// request: a timeout, a rate limit or a server error, which may pass.
func (e *StatusError) Transient() bool {
	return e.Status == http.StatusRequestTimeout || e.Status == http.StatusTooManyRequests || e.Status >= 500
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("Error while requesting %s from %s; status: %d", e.Path, e.Service, e.Status)
}

// Get calls base+path as the token and decodes the response into out. It
// returns the response's headers. A response that is not a success fails
// with a *StatusError, without its body, which may hold secrets.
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
		// Read a little of the body so the connection can be reused.
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4<<10))
		return nil, &StatusError{Service: c.Service, Path: path, Status: res.StatusCode}
	}
	return res.Header, json.NewDecoder(io.LimitReader(res.Body, 10<<20)).Decode(out)
}

// GraphQL posts the query to a GraphQL endpoint as the token and decodes
// its data into out. The first error the endpoint reports fails the call
// with its message. Nil variables are left out of the request.
func (c APIClient) GraphQL(ctx context.Context, endpoint, token, query string, variables map[string]any, out any) error {
	payload := map[string]any{"query": query}
	if variables != nil {
		payload["variables"] = variables
	}
	raw, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	body := struct {
		Data   any `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}{Data: out}

	// A GraphQL error may come with a status that is not a success.
	if err := json.NewDecoder(io.LimitReader(res.Body, 10<<20)).Decode(&body); err != nil || (len(body.Errors) == 0 && res.StatusCode != http.StatusOK) {
		return fmt.Errorf("Error while requesting %s; status: %d", c.Service, res.StatusCode)
	}
	if len(body.Errors) > 0 {
		return errors.New(body.Errors[0].Message)
	}
	return nil
}

// RequestToken posts body to an OAuth token endpoint, with header added,
// and reads the token it answers with. Form values go form-encoded, as
// Linear and Figma take them; anything else goes as JSON.
func (c APIClient) RequestToken(ctx context.Context, tokenURL string, body any, header http.Header) (*TokenResponse, error) {
	var (
		raw         []byte
		contentType string
	)
	if form, ok := body.(url.Values); ok {
		raw, contentType = []byte(form.Encode()), "application/x-www-form-urlencoded"
	} else {
		raw, _ = json.Marshal(body)
		contentType = "application/json"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}

	// Canonical keys, so the client strips credentials on redirects to
	// other hosts and the headers set below replace the caller's.
	for k, v := range header {
		req.Header[http.CanonicalHeaderKey(k)] = v
	}
	req.Header.Set("Content-Type", contentType)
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
