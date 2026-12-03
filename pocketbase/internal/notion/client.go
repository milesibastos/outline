package notion

// This file is NotionClient (plugins/notion/server/notion.ts): the calls
// an import makes to Notion's API, paced and retried as the Node client
// paces and retries them.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/sync/errgroup"
)

// notionVersion is the API version of @notionhq/client 2, which the Node
// server uses.
const notionVersion = "2022-06-28"

// Error codes of Notion's API (APIErrorCode).
const (
	CodeObjectNotFound = "object_not_found"
	CodeUnauthorized   = "unauthorized"
	CodeRateLimited    = "rate_limited"
)

// Limits of the titles the import keeps (CollectionValidation.maxNameLength
// and DocumentValidation.maxTitleLength).
const (
	MaxCollectionNameLength = 100
	MaxDocumentTitleLength  = 100
)

// PageType is PageType: a Notion page or database.
const (
	TypePage     = "page"
	TypeDatabase = "database"
)

// APIError is an answer of Notion's API that is not a success. Code and
// Message are empty when the body is not one of Notion's errors, as
// UnknownHTTPResponseError.
type APIError struct {
	Status        int
	Code, Message string
	retryAfter    time.Duration
}

func (e *APIError) Error() string {
	if e.Code == "" {
		return fmt.Sprintf("Request to Notion API failed with status: %d", e.Status)
	}
	return e.Message
}

// IsCode reports whether err is an APIError with one of the codes.
func IsCode(err error, codes ...string) bool {
	code := errorCode(err)
	return code != "" && slices.Contains(codes, code)
}

// errorCode is the code of the APIError in err, or "" when there is none.
func errorCode(err error) string {
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return apiErr.Code
	}
	return ""
}

// Page is Page: a page or database, by its id, with its title and emoji.
type Page struct {
	Type  string `json:"type"`
	ID    string `json:"id"`
	Name  string `json:"name"`
	Emoji string `json:"emoji,omitempty"`
}

// PageInfo is a page's or database's title, emoji, author and dates.
type PageInfo struct {
	Title     string
	Emoji     string
	Author    string
	CreatedAt *time.Time
	UpdatedAt *time.Time
}

// Block is a block as Notion's API returns it, with the blocks it holds
// under "children", as the Node client adds them.
type Block map[string]any

// ID is the block's id.
func (b Block) ID() string { s, _ := b["id"].(string); return s }

// Type is the block's type, such as "paragraph" or "child_page".
func (b Block) Type() string { s, _ := b["type"].(string); return s }

// Children are the blocks the block holds.
func (b Block) Children() []Block { c, _ := b["children"].([]Block); return c }

func (b Block) hasChildren() bool { v, _ := b["has_children"].(bool); return v }

// Client calls Notion's API as an integration's token.
type Client struct {
	cfg   Config
	token string

	// interval is the time between two requests: the Node client sends
	// three a second, spread evenly.
	interval time.Duration

	// retryDelay is the delay retries back off from.
	retryDelay time.Duration

	mu          sync.Mutex
	next        time.Time
	pausedUntil time.Time

	// names caches the users' names by id, as the pages of a workspace
	// have few authors.
	names sync.Map

	// now and sleep are the clock, for tests.
	now   func() time.Time
	sleep func(ctx context.Context, d time.Duration) error
}

// Retry limits and page size of the Node client.
const (
	pageSize             = 100
	maxRetries           = 3
	maxRateLimitRetries  = 8
	maxServerErrorRetry  = 8
	maxRateLimitDelay    = time.Minute
	defaultRetryDelay    = time.Second
	defaultInterval      = time.Second / 3
	requestTimeout       = time.Minute
	maxResponseBodyBytes = 50 << 20
)

// skipChildrenOf are the blocks whose children are not read: other pages,
// read by tasks of their own, and blocks the API does not support.
var skipChildrenOf = map[string]bool{"unsupported": true, "child_page": true, "child_database": true}

// NewClient returns a client of Notion's API as the token.
func (cfg Config) NewClient(token string) *Client {
	cfg = cfg.withDefaults()
	return &Client{
		cfg: cfg, token: token, interval: defaultInterval, retryDelay: defaultRetryDelay,
		now: time.Now, sleep: sleepContext,
	}
}

func sleepContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// do sends a request, retried as fetchWithRetry retries it, and decodes
// the answer into out.
func (c *Client) do(ctx context.Context, method, path string, query url.Values, body, out any) error {
	var retries, rateLimitRetries, serverErrorRetries int
	for {
		if err := c.acquire(ctx); err != nil {
			return err
		}
		err := c.send(ctx, method, path, query, body, out)
		if err == nil || ctx.Err() != nil {
			return err
		}

		// A timeout is tried again a few times.
		if isTimeout(err) {
			if retries < maxRetries {
				retries++
				delay := c.retryDelay * time.Duration(retries)
				c.cfg.Logger.Info(fmt.Sprintf("Notion API timed out, retrying in %dms (retry %d/%d)", delay.Milliseconds(), retries, maxRetries))
				if err := c.sleep(ctx, delay); err != nil {
					return err
				}
				continue
			}
			c.cfg.Logger.Warn(fmt.Sprintf("Notion API timed out after %d retries", maxRetries), "error", err.Error())
			return err
		}

		var apiErr *APIError
		if !errors.As(err, &apiErr) {
			return err
		}

		// A rate limit pauses every request of the client, not only this
		// one, for as long as Notion asks.
		if apiErr.Code == CodeRateLimited {
			delay := apiErr.retryAfter
			if delay == 0 {
				delay = min(c.retryDelay<<rateLimitRetries, maxRateLimitDelay)
			}
			c.mu.Lock()
			if until := c.now().Add(delay); until.After(c.pausedUntil) {
				c.pausedUntil = until
			}
			c.mu.Unlock()
			if rateLimitRetries < maxRateLimitRetries {
				rateLimitRetries++
				c.cfg.Logger.Info(fmt.Sprintf("Notion API rate limit hit, retrying in %dms (retry %d/%d)", delay.Milliseconds(), rateLimitRetries, maxRateLimitRetries))
				continue
			}
			c.cfg.Logger.Warn(fmt.Sprintf("Notion API rate limit exceeded after %d retries", maxRateLimitRetries), "error", err.Error())
		}

		// Notion's API fails now and then, so server errors are retried
		// for longer.
		if apiErr.Status >= 500 {
			if serverErrorRetries < maxServerErrorRetry {
				serverErrorRetries++
				delay := c.retryDelay << (serverErrorRetries - 1)
				c.cfg.Logger.Info(fmt.Sprintf("Notion API returned %d, retrying in %dms (retry %d/%d)", apiErr.Status, delay.Milliseconds(), serverErrorRetries, maxServerErrorRetry))
				if err := c.sleep(ctx, delay); err != nil {
					return err
				}
				continue
			}
			c.cfg.Logger.Warn(fmt.Sprintf("Notion API returned %d after %d retries", apiErr.Status, maxServerErrorRetry), "error", err.Error())
		}
		return err
	}
}

// isTimeout reports whether the request timed out (RequestTimeoutError).
func isTimeout(err error) bool {
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

// acquire waits for the request's turn, and for a rate limit pause to end.
func (c *Client) acquire(ctx context.Context) error {
	for {
		c.mu.Lock()
		now := c.now()
		if wait := c.pausedUntil.Sub(now); wait > 0 {
			c.mu.Unlock()
			if err := c.sleep(ctx, wait); err != nil {
				return err
			}
			continue
		}
		slot := now
		if c.next.After(now) {
			slot = c.next
		}
		c.next = slot.Add(c.interval)
		c.mu.Unlock()
		if err := c.sleep(ctx, slot.Sub(now)); err != nil {
			return err
		}

		// A pause can start while the request waits for its turn.
		c.mu.Lock()
		paused := c.now().Before(c.pausedUntil)
		c.mu.Unlock()
		if !paused {
			return nil
		}
	}
}

// send makes one request to the API.
func (c *Client) send(ctx context.Context, method, path string, query url.Values, body, out any) error {
	u := c.cfg.APIURL + "/v1/" + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(raw)
	}
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, u, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Notion-Version", notionVersion)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.cfg.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	limited := io.LimitReader(res.Body, maxResponseBodyBytes)
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		raw, err := io.ReadAll(limited)
		if err != nil {
			return err
		}
		return newAPIError(res, raw)
	}
	dec := json.NewDecoder(limited)
	dec.UseNumber()
	return dec.Decode(out)
}

// newAPIError reads Notion's error from an answer, or keeps only its
// status when the body is not one.
func newAPIError(res *http.Response, raw []byte) *APIError {
	e := &APIError{Status: res.StatusCode}
	var body struct {
		Object  string `json:"object"`
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &body) == nil && body.Object == "error" && body.Code != "" {
		e.Code, e.Message = body.Code, body.Message
	}
	if s, err := strconv.Atoi(res.Header.Get("Retry-After")); err == nil {
		e.retryAfter = time.Duration(s) * time.Second
	}
	return e
}

// list is a page of a list endpoint.
type list[T any] struct {
	Results    []T     `json:"results"`
	HasMore    bool    `json:"has_more"`
	NextCursor *string `json:"next_cursor"`
}

// paginate calls a list endpoint until its last page.
func paginate[T any](fetch func(cursor string) (*list[T], error)) ([]T, error) {
	// An empty list is [], as the sidecar takes a page's blocks.
	out := []T{}
	var cursor string
	for {
		page, err := fetch(cursor)
		if err != nil {
			return nil, err
		}
		out = append(out, page.Results...)
		if !page.HasMore || page.NextCursor == nil {
			return out, nil
		}
		cursor = *page.NextCursor
	}
}

// pagedBody is the body of a POST list endpoint.
func pagedBody(cursor string) map[string]any {
	body := map[string]any{"page_size": pageSize}
	if cursor != "" {
		body["start_cursor"] = cursor
	}
	return body
}

// object is a page or database of the API, with the fields the import
// reads.
type object struct {
	Object string `json:"object"`
	ID     string `json:"id"`
	Parent struct {
		Type string `json:"type"`
	} `json:"parent"`
	Icon *struct {
		Type  string `json:"type"`
		Emoji string `json:"emoji"`
	} `json:"icon"`

	// URL and Title are kept raw: an object without them is not complete
	// (isFullPage and isFullDatabase).
	URL        json.RawMessage            `json:"url"`
	Title      json.RawMessage            `json:"title"`
	Properties map[string]json.RawMessage `json:"properties"`
	CreatedBy  struct {
		ID string `json:"id"`
	} `json:"created_by"`
	CreatedTime    string `json:"created_time"`
	LastEditedTime string `json:"last_edited_time"`
}

type richText struct {
	PlainText string `json:"plain_text"`
}

// full reports whether the object is complete, not only its id.
func (o *object) full() bool {
	if o.Object == "database" {
		return o.Title != nil
	}
	return o.URL != nil
}

// title is parseTitle: the page's title property, or the database's
// title, cut to maxLength.
func (o *object) title(maxLength int) string {
	var texts []richText
	if o.Object != "page" {
		_ = json.Unmarshal(o.Title, &texts)
	} else {
		for _, raw := range o.Properties {
			var prop struct {
				Type  string     `json:"type"`
				Title []richText `json:"title"`
			}
			if json.Unmarshal(raw, &prop) == nil && prop.Type == "title" {
				texts = prop.Title
				break
			}
		}
	}
	var b strings.Builder
	for _, t := range texts {
		b.WriteString(t.PlainText)
	}
	return truncate(b.String(), maxLength)
}

// emoji is parseEmoji: other icons are files, which the import leaves out.
func (o *object) emoji() string {
	if o.Icon != nil && o.Icon.Type == "emoji" {
		return o.Icon.Emoji
	}
	return ""
}

func (o *object) pageType() string {
	if o.Object == "page" {
		return TypePage
	}
	return TypeDatabase
}

// truncate is lodash's truncate with its "..." omission.
func truncate(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n-3]) + "..."
}

// FetchRootPages is fetchRootPages: the pages and databases at the top of
// the workspace that the integration can read.
func (c *Client) FetchRootPages(ctx context.Context) ([]Page, error) {
	results, err := paginate(func(cursor string) (*list[object], error) {
		var page list[object]
		return &page, c.do(ctx, http.MethodPost, "search", nil, pagedBody(cursor), &page)
	})
	if err != nil {
		return nil, err
	}
	var pages []Page
	for _, item := range results {
		if !item.full() || item.Parent.Type != "workspace" {
			continue
		}
		pages = append(pages, Page{Type: item.pageType(), ID: item.ID, Name: item.title(MaxCollectionNameLength), Emoji: item.emoji()})
	}
	return pages, nil
}

// PageContent is a page's info and blocks.
type PageContent struct {
	PageInfo
	Blocks []Block
}

// FetchPage is fetchPage: the page's info and its blocks, with the blocks
// they hold.
func (c *Client) FetchPage(ctx context.Context, id string, titleMaxLength int) (*PageContent, error) {
	var page object
	if err := c.do(ctx, http.MethodGet, "pages/"+url.PathEscape(id), nil, nil, &page); err != nil {
		return nil, err
	}
	info, err := c.info(ctx, &page, titleMaxLength)
	if err != nil {
		return nil, err
	}
	blocks, err := c.blockChildren(ctx, id)
	if err != nil {
		return nil, err
	}
	return &PageContent{PageInfo: *info, Blocks: blocks}, nil
}

// DatabaseContent is a database's info and pages.
type DatabaseContent struct {
	PageInfo
	Pages []Page
}

// FetchDatabase is fetchDatabase: the database's info and its pages.
func (c *Client) FetchDatabase(ctx context.Context, id string, titleMaxLength int) (*DatabaseContent, error) {
	var db object
	if err := c.do(ctx, http.MethodGet, "databases/"+url.PathEscape(id), nil, nil, &db); err != nil {
		return nil, err
	}
	info, err := c.info(ctx, &db, titleMaxLength)
	if err != nil {
		return nil, err
	}
	pages, err := c.queryDatabase(ctx, id)
	if err != nil {
		return nil, err
	}
	return &DatabaseContent{PageInfo: *info, Pages: pages}, nil
}

// info is fetchPageInfo and fetchDatabaseInfo.
func (c *Client) info(ctx context.Context, o *object, titleMaxLength int) (*PageInfo, error) {
	author, err := c.username(ctx, o.CreatedBy.ID)
	if err != nil {
		return nil, err
	}
	return &PageInfo{
		Title: o.title(titleMaxLength), Emoji: o.emoji(), Author: author,
		CreatedAt: parseTime(o.CreatedTime), UpdatedAt: parseTime(o.LastEditedTime),
	}, nil
}

func parseTime(s string) *time.Time {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return nil
	}
	return &t
}

// blockChildren is fetchBlockChildren: the blocks in a block, each with
// the blocks it holds. Blocks the integration cannot read are left out.
func (c *Client) blockChildren(ctx context.Context, id string) ([]Block, error) {
	blocks, err := paginate(func(cursor string) (*list[Block], error) {
		q := url.Values{"page_size": {strconv.Itoa(pageSize)}}
		if cursor != "" {
			q.Set("start_cursor", cursor)
		}
		var page list[Block]
		return &page, c.do(ctx, http.MethodGet, "blocks/"+url.PathEscape(id)+"/children", q, nil, &page)
	})
	if err == nil {
		// A failure stops the other blocks' reads, as the page fails.
		g, gctx := errgroup.WithContext(ctx)
		for _, block := range blocks {
			if !block.hasChildren() || skipChildrenOf[block.Type()] {
				continue
			}
			g.Go(func() error {
				children, err := c.blockChildren(gctx, block.ID())
				block["children"] = children
				return err
			})
		}
		err = g.Wait()
	}
	if IsCode(err, CodeObjectNotFound, CodeUnauthorized) {
		c.cfg.Logger.Warn(fmt.Sprintf("Skipping Notion block children for %s - Error code: %s", id, errorCode(err)))
		return []Block{}, nil
	}
	return blocks, err
}

// queryDatabase is queryDatabase: the database's pages, with their titles
// only.
func (c *Client) queryDatabase(ctx context.Context, id string) ([]Page, error) {
	results, err := paginate(func(cursor string) (*list[object], error) {
		var page list[object]
		return &page, c.do(ctx, http.MethodPost, "databases/"+url.PathEscape(id)+"/query", url.Values{"filter_properties": {"title"}}, pagedBody(cursor), &page)
	})
	if IsCode(err, CodeObjectNotFound, CodeUnauthorized) {
		c.cfg.Logger.Warn(fmt.Sprintf("Skipping Notion database query for %s - Error code: %s", id, errorCode(err)))
		return []Page{}, nil
	}
	if err != nil {
		return nil, err
	}
	pages := []Page{}
	for _, item := range results {
		if item.Object == "page" && item.full() {
			pages = append(pages, Page{Type: TypePage, ID: item.ID, Name: item.title(MaxDocumentTitleLength), Emoji: item.emoji()})
		}
	}
	return pages, nil
}

// user is a Notion user, a person or a bot.
type user struct {
	Type string  `json:"type"`
	Name *string `json:"name"`
	Bot  struct {
		Owner *struct {
			Type string `json:"type"`
			User *struct {
				Type *string `json:"type"`
				Name *string `json:"name"`
			} `json:"user"`
		} `json:"owner"`
	} `json:"bot"`
}

// username is fetchUsername: a person's name, or the name of the user who
// owns a bot. An unknown user is "Unknown".
func (c *Client) username(ctx context.Context, id string) (string, error) {
	if name, ok := c.names.Load(id); ok {
		return name.(string), nil
	}
	name, err := c.fetchUsername(ctx, id)
	if err == nil {
		c.names.Store(id, name)
	}
	return name, err
}

func (c *Client) fetchUsername(ctx context.Context, id string) (string, error) {
	var u user
	err := c.do(ctx, http.MethodGet, "users/"+url.PathEscape(id), nil, nil, &u)
	if IsCode(err, CodeObjectNotFound) {
		return "Unknown", nil
	}
	if err != nil {
		return "", err
	}
	name := u.Name
	if owner := u.Bot.Owner; u.Type != "person" && owner != nil && owner.Type == "user" && owner.User != nil && owner.User.Type != nil {
		name = owner.User.Name
	}
	if name == nil {
		return "", nil
	}
	return *name, nil
}
