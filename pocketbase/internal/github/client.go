package github

import (
	"bytes"
	"context"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/oauth2"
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
	if err := c.request(ctx, http.MethodPost, fmt.Sprintf("/app/installations/%d/access_tokens", id), appToken, &out); err != nil {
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

// forgetInstallationToken drops the cached token of the installation, so
// the next call gets a new one.
func (c *client) forgetInstallationToken(id int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.tokens, id)
}

// asApp calls an /app endpoint with the app's token.
func (c *client) asApp(ctx context.Context, method, path string, out any) error {
	token, err := c.appJWT()
	if err != nil {
		return err
	}
	return c.request(ctx, method, path, token, out)
}

// request calls the REST API with the token and decodes the response into
// out, when not nil.
func (c *client) request(ctx context.Context, method, path, token string, out any) error {
	return c.send(ctx, method, path, token, mediaJSON, nil, out)
}

// send calls the API with the media type to accept and a JSON body, when
// not nil.
func (c *client) send(ctx context.Context, method, path, token, accept string, body, out any) error {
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

// graphql runs a GraphQL query and decodes its data into out. Errors in the
// response fail it, as octokit.graphql does.
func (c *client) graphql(ctx context.Context, token, query string, variables map[string]any, out any) error {
	var res struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := c.send(ctx, http.MethodPost, "/graphql", token, mediaJSON, map[string]any{"query": query, "variables": variables}, &res); err != nil {
		return err
	}
	if len(res.Errors) > 0 {
		return fmt.Errorf("GitHub GraphQL: %s", res.Errors[0].Message)
	}
	return json.Unmarshal(res.Data, out)
}

// paginate calls a list endpoint page by page, 100 items at a time, and
// passes each page to read, which returns how many items it held: a page
// of fewer than 100, or 0 to stop early, is the last.
func (c *client) paginate(ctx context.Context, path, token string, read func(raw json.RawMessage) (int, error)) error {
	for page := 1; ; page++ {
		var raw json.RawMessage
		if err := c.request(ctx, http.MethodGet, path+"?per_page=100&page="+strconv.Itoa(page), token, &raw); err != nil {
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
	cfg := &oauth2.Config{
		ClientID:     c.clientID,
		ClientSecret: c.clientSecret,
		Endpoint:     oauth2.Endpoint{TokenURL: c.webURL + "/login/oauth/access_token", AuthStyle: oauth2.AuthStyleInParams},
	}
	token, err := cfg.Exchange(context.WithValue(ctx, oauth2.HTTPClient, c.http), code, oauth2.SetAuthURLParam("state", state))
	if err != nil {
		return "", err
	}
	return token.AccessToken, nil
}
