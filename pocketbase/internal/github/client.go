package github

import (
	"bytes"
	"context"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// client calls GitHub's REST and GraphQL APIs as the GitHub app, as one of
// its installations, or as a user (the octokit clients of github.ts).
type client struct {
	appID        string
	key          *rsa.PrivateKey
	clientID     string
	clientSecret string
	apiURL       string
	webURL       string
	http         *http.Client

	// tokens caches installation tokens until shortly before they expire,
	// as @octokit/auth-app does.
	mu     sync.Mutex
	tokens map[int64]installationToken
}

type installationToken struct {
	token   string
	expires time.Time
}

// apiError is a response that is not a success (octokit's RequestError).
type apiError struct {
	Status  int
	Message string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("GitHub responded %d: %s", e.Status, e.Message)
}

// The media types of GitHub's API: JSON, and JSON with the text of
// Markdown bodies (body_text).
const (
	mediaJSON = "application/vnd.github+json"
	mediaText = "application/vnd.github.text+json"
)

// appJWT is the app's own token, which /app endpoints take: an RS256 JWT
// issued a minute ago, to allow for clock drift, and valid for ten minutes.
func (c *client) appJWT() (string, error) {
	now := time.Now()
	return jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{
		"iat": now.Add(-time.Minute).Unix(),
		"exp": now.Add(9 * time.Minute).Unix(),
		"iss": c.appID,
	}).SignedString(c.key)
}

// installationToken returns a token for the installation.
func (c *client) installationToken(ctx context.Context, id int64) (string, error) {
	c.mu.Lock()
	t, ok := c.tokens[id]
	c.mu.Unlock()
	if ok && time.Now().Before(t.expires) {
		return t.token, nil
	}
	appToken, err := c.appJWT()
	if err != nil {
		return "", err
	}
	var out struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if err := c.request(ctx, http.MethodPost, fmt.Sprintf("/app/installations/%d/access_tokens", id), appToken, mediaJSON, nil, &out); err != nil {
		return "", err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.tokens == nil {
		c.tokens = map[int64]installationToken{}
	}
	c.tokens[id] = installationToken{token: out.Token, expires: out.ExpiresAt.Add(-5 * time.Minute)}
	return out.Token, nil
}

// asApp calls an /app endpoint with the app's token.
func (c *client) asApp(ctx context.Context, method, path string, out any) error {
	token, err := c.appJWT()
	if err != nil {
		return err
	}
	return c.request(ctx, method, path, token, mediaJSON, nil, out)
}

// asInstallation calls an endpoint as the installation.
func (c *client) asInstallation(ctx context.Context, id int64, method, path, accept string, body, out any) error {
	token, err := c.installationToken(ctx, id)
	if err != nil {
		return err
	}
	return c.request(ctx, method, path, token, accept, body, out)
}

// request calls the REST API with the token and decodes the response into
// out, when not nil.
func (c *client) request(ctx context.Context, method, path, token, accept string, body, out any) error {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.apiURL+path, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 10<<20))
	if err != nil {
		return err
	}
	if res.StatusCode >= 300 {
		var msg struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(raw, &msg)
		return &apiError{Status: res.StatusCode, Message: msg.Message}
	}
	if out == nil || len(raw) == 0 {
		return nil
	}
	return json.Unmarshal(raw, out)
}

// paginate calls a list endpoint page by page, 100 items at a time, and
// passes each page to read, which returns how many items it held.
func (c *client) paginate(ctx context.Context, path, token string, read func(raw json.RawMessage) (int, error)) error {
	sep := "?"
	if u, err := url.Parse(path); err == nil && u.RawQuery != "" {
		sep = "&"
	}
	for page := 1; ; page++ {
		var raw json.RawMessage
		if err := c.request(ctx, http.MethodGet, path+sep+"per_page=100&page="+strconv.Itoa(page), token, mediaJSON, nil, &raw); err != nil {
			return err
		}
		n, err := read(raw)
		if err != nil || n < 100 {
			return err
		}
	}
}

// userToken exchanges the code GitHub sent back for the user's token, as
// the oauth-user strategy of @octokit/auth-app does.
func (c *client) userToken(ctx context.Context, code, state string) (string, error) {
	form := url.Values{"client_id": {c.clientID}, "client_secret": {c.clientSecret}, "code": {code}}
	if state != "" {
		form.Set("state", state)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.webURL+"/login/oauth/access_token", bytes.NewBufferString(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	res, err := c.http.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	var out struct {
		AccessToken      string `json:"access_token"`
		Error            string `json:"error"`
		ErrorDescription string `json:"error_description"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&out); err != nil {
		return "", err
	}
	if out.AccessToken == "" {
		return "", fmt.Errorf("GitHub refused the code: %s %s", out.Error, out.ErrorDescription)
	}
	return out.AccessToken, nil
}
