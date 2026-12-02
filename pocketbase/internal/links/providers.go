package links

import (
	"cmp"
	"context"
	"errors"
	"time"

	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/cache"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
)

// Unfurl is what an unfurl provider makes of an external URL: the fields
// of an issue, a pull request, a project or a URL (UnfurlResourceType).
type Unfurl map[string]any

// The types of the unfurls of plugins (UnfurlResourceType).
const (
	TypeURL     = "url"
	TypeIssue   = "issue"
	TypePR      = "pull"
	TypeProject = "project"
)

// UnfurlError is UnfurlError: a provider recognized the URL but could not
// unfurl it. It is cached for CacheExpiry, or a minute when that is 0, so
// that the provider is not asked again meanwhile.
type UnfurlError struct {
	Message     string
	CacheExpiry time.Duration
}

func (e *UnfurlError) Error() string { return e.Message }

// UnfurlProvider is a Hook.UnfurlProvider plugin, which unfurls the
// external URLs of a service with the workspace's credentials.
type UnfurlProvider struct {
	// Name names the provider in logs.
	Name string

	// Unfurl returns the unfurl of url for the actor, or nil when the
	// provider does not know url. An *UnfurlError is cached as one; any
	// other error fails the request.
	Unfurl func(ctx context.Context, app core.App, url string, actor *policy.Actor) (Unfurl, error)

	// CacheExpiry is how long an unfurl is cached.
	CacheExpiry time.Duration
}

// unfurlErrorExpiry is how long an UnfurlError is cached by default.
const unfurlErrorExpiry = time.Minute

// unfurlPrefix is RedisPrefixHelper.getUnfurlPrefix: the prefix of the
// cached unfurls of a team, or of every team when teamID is empty.
func unfurlPrefix(teamID string) string {
	if teamID == "" {
		return "unfurl:"
	}
	return "unfurl:" + teamID + ":"
}

// ClearUnfurls drops the cached unfurls of a team, which may be stale once
// it connects or removes an integration.
func ClearUnfurls(teamID string) {
	cache.Default.Clear(unfurlPrefix(teamID))
}

// cachedUnfurl is an unfurl, or a cached error when failed is set.
type cachedUnfurl struct {
	unfurl Unfurl
	failed bool
}

// external unfurls an external URL with the first provider that knows it,
// cached per user for the provider's expiry. It returns nil when no
// provider unfurls the URL.
func (u *unfurler) external(ctx context.Context, app core.App, actor *policy.Actor, url string) (Unfurl, error) {
	key := unfurlPrefix(actor.TeamID()) + actor.User.Id + ":" + url

	// The result is shared and stored, so a provider's request is not
	// canceled with the request that starts it.
	ctx = context.WithoutCancel(ctx)
	result, _, err := cache.GetOrSetTTL(cache.Default, key, func() (cachedUnfurl, time.Duration, bool, error) {
		for _, p := range u.providers {
			unfurl, err := p.Unfurl(ctx, app, url, actor)
			var unfurlErr *UnfurlError
			switch {
			case errors.As(err, &unfurlErr):
				return cachedUnfurl{failed: true}, cmp.Or(unfurlErr.CacheExpiry, unfurlErrorExpiry), true, nil
			case err != nil:
				return cachedUnfurl{}, 0, false, err
			case unfurl != nil:
				return cachedUnfurl{unfurl: unfurl}, p.CacheExpiry, true, nil
			}
		}
		return cachedUnfurl{}, 0, false, nil
	})
	if err != nil || result.failed {
		return nil, err
	}
	return result.unfurl, nil
}

// presentUnfurl is presentUnfurl for the unfurls of plugins: issues, pull
// requests and projects are passed on as the plugin made them, and URLs
// keep only their own fields, so that no other metadata is exposed.
func presentUnfurl(u Unfurl) Unfurl {
	switch u["type"] {
	case TypeIssue, TypePR, TypeProject:
		return u
	}
	out := Unfurl{"type": TypeURL}
	for _, k := range []string{"url", "title", "description", "color", "thumbnailUrl", "faviconUrl"} {
		if v, ok := u[k]; ok {
			out[k] = v
		}
	}
	return out
}
