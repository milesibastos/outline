package gitlab

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"sync"

	"github.com/milesibastos/outline/pocketbase/internal/integrations"
)

// The GitLab class of plugins/gitlab/server/gitlab.ts: calls to the API of
// gitlab.com or of a self-hosted instance.

// maxPages is how many pages of a list are read at most.
const maxPages = 10

// client calls GitLab's API.
type client struct {
	http *http.Client

	// defaultURL is gitlab.com, for tests.
	defaultURL string
}

// base is the instance's URL: the integration's, or gitlab.com.
func (c *client) base(instance string) string {
	if instance == "" {
		return c.defaultURL
	}
	return instance
}

// get calls the REST API as the token and decodes the response into out.
// It returns the response's headers. A response that is not a success
// fails without its body, which may hold secrets.
func (c *client) get(ctx context.Context, instance, token, path string, out any) (http.Header, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base(instance)+"/api/v4"+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil, fmt.Errorf("Error while requesting %s from GitLab; status: %d", path, res.StatusCode)
	}
	return res.Header, json.NewDecoder(io.LimitReader(res.Body, 10<<20)).Decode(out)
}

// requestToken asks the instance for an access token (GitLab.requestToken).
func (c *client) requestToken(ctx context.Context, instance string, body map[string]string) (*integrations.TokenResponse, error) {
	raw, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, oauthURL(c.base(instance))+"/token", bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	res, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Error while requesting access token from GitLab; status: %d", res.StatusCode)
	}
	var token integrations.TokenResponse
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&token); err != nil {
		return nil, err
	}

	// AccessTokenResponseSchema requires a token: an answer without one
	// would otherwise clear the stored token.
	if token.AccessToken == "" {
		return nil, errors.New("Error while requesting access token from GitLab; no access token in the response")
	}
	return &token, nil
}

// glUser is a GitLab user (UserSchema).
type glUser struct {
	ID        int64  `json:"id"`
	Username  string `json:"username"`
	AvatarURL string `json:"avatar_url"`
}

// issue is an issue or an epic. Epics' labels are names only, without
// their color.
type issue struct {
	IID         int64             `json:"iid"`
	Title       string            `json:"title"`
	Description string            `json:"description"`
	WebURL      string            `json:"web_url"`
	State       string            `json:"state"`
	Author      *glUser           `json:"author"`
	Labels      []json.RawMessage `json:"labels"`
	CreatedAt   string            `json:"created_at"`
}

type mergeRequest struct {
	IID         int64  `json:"iid"`
	Title       string `json:"title"`
	Description string `json:"description"`
	WebURL      string `json:"web_url"`
	State       string `json:"state"`
	Author      glUser `json:"author"`
	Draft       bool   `json:"draft"`
	MergedAt    string `json:"merged_at"`
	CreatedAt   string `json:"created_at"`
}

type project struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	WebURL      string `json:"web_url"`
	AvatarURL   string `json:"avatar_url"`
	Visibility  string `json:"visibility"`
	Owner       *struct {
		Name      string `json:"name"`
		AvatarURL string `json:"avatar_url"`
	} `json:"owner"`
	Topics    []string `json:"topics"`
	CreatedAt string   `json:"created_at"`
}

type issueStatistics struct {
	Statistics struct {
		Counts struct {
			Opened int64 `json:"opened"`
			Closed int64 `json:"closed"`
		} `json:"counts"`
	} `json:"statistics"`
}

// simpleProject is a project in a list (SimpleProjectSchema).
type simpleProject struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	Namespace struct {
		ID       int64  `json:"id"`
		FullPath string `json:"full_path"`
	} `json:"namespace"`
}

// projectPath is the API path of a project, by its full path.
func projectPath(path string) string { return "/projects/" + url.PathEscape(path) }

// issue is GitLab.getIssue.
func (c *client) issue(ctx context.Context, instance, token, path string, id int64) (*issue, error) {
	var list []issue
	if _, err := c.get(ctx, instance, token, fmt.Sprintf("%s/issues?iids[]=%d&with_labels_details=true", projectPath(path), id), &list); err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, fmt.Errorf("Issue %d not found in project %s", id, path)
	}
	return &list[0], nil
}

// epic is GitLab.getEpic: an epic of a group.
func (c *client) epic(ctx context.Context, instance, token, group string, id int64) (*issue, error) {
	var out issue
	_, err := c.get(ctx, instance, token, fmt.Sprintf("/groups/%s/epics/%d", url.PathEscape(group), id), &out)
	return &out, err
}

// mergeRequest is GitLab.getMergeRequest.
func (c *client) mergeRequest(ctx context.Context, instance, token, path string, id int64) (*mergeRequest, error) {
	var out mergeRequest
	_, err := c.get(ctx, instance, token, fmt.Sprintf("%s/merge_requests/%d", projectPath(path), id), &out)
	return &out, err
}

// project is GitLab.getProject: a project and its issue statistics, which
// are nil when they fail, since they can be slow for projects with many
// issues.
func (c *client) project(ctx context.Context, instance, token, path string) (*project, *issueStatistics, error) {
	var (
		p        project
		stats    issueStatistics
		statsErr error
		wg       sync.WaitGroup
	)
	wg.Go(func() { _, statsErr = c.get(ctx, instance, token, projectPath(path)+"/issues_statistics", &stats) })
	_, err := c.get(ctx, instance, token, projectPath(path), &p)
	wg.Wait()
	if err != nil {
		return nil, nil, err
	}
	if statsErr != nil {
		return &p, nil, nil
	}
	return &p, &stats, nil
}

// currentUser is GitLab.getCurrentUser.
func (c *client) currentUser(ctx context.Context, instance, token string) (*glUser, error) {
	var out glUser
	_, err := c.get(ctx, instance, token, "/user", &out)
	return &out, err
}

// projects is GitLab.getProjects: the projects the user maintains, at
// most maxPages pages of them.
func (c *client) projects(ctx context.Context, instance, token string) ([]simpleProject, error) {
	var all []simpleProject
	page := "1"
	for i := 0; i < maxPages && page != ""; i++ {
		var list []simpleProject

		// At least Maintainer access, which keeps the list short.
		h, err := c.get(ctx, instance, token, "/projects?simple=true&min_access_level=40&per_page=100&page="+url.QueryEscape(page), &list)
		if err != nil {
			return nil, err
		}
		all = append(all, list...)
		page = h.Get("X-Next-Page")
	}
	return all, nil
}

// itoa formats an id.
func itoa(n int64) string { return strconv.FormatInt(n, 10) }
