package integrations

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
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
	return &token, nil
}

// Pending matches the user's IntegrationAuthentications of the service
// that a connect endpoint left for a self-hosted instance: with the
// instance's OAuth app and no token yet.
func Pending(service, userID, teamID string) dbx.HashExp {
	return dbx.HashExp{"service": service, "userId": userID, "teamId": teamID, "token": ""}
}

// PendingAuthentication is the first of them, or nil.
func PendingAuthentication(app core.App, service, userID, teamID string) (*core.Record, error) {
	rec := &core.Record{}
	err := app.RecordQuery(AuthenticationsCollection).AndWhere(Pending(service, userID, teamID)).Limit(1).One(rec)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return rec, err
}
