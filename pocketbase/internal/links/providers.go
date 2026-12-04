package links

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"sync"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/cache"
	"github.com/milesibastos/outline/pocketbase/internal/integrations"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
)

// Unfurl is what an unfurl provider makes of an external URL: the fields
// of an issue, a pull request, a project or a URL (present.UnfurlType*).
type Unfurl = map[string]any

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

	// CacheExpiry is how long an unfurl is cached, or an hour when it is 0
	// (the defaultCacheExpiry of urls.unfurl).
	CacheExpiry time.Duration

	// Fallback marks a provider that unfurls any URL, so it is asked after
	// the others (PluginPriority.VeryLow).
	Fallback bool
}

// sortProviders leaves out nil providers, of plugins that are off, and
// puts fallbacks last.
func sortProviders(providers []*UnfurlProvider) []UnfurlProvider {
	var out []UnfurlProvider
	for _, p := range providers {
		if p != nil {
			out = append(out, *p)
		}
	}
	slices.SortStableFunc(out, func(a, b UnfurlProvider) int {
		switch {
		case a.Fallback == b.Fallback:
			return 0
		case a.Fallback:
			return 1
		}
		return -1
	})
	return out
}

const (
	// unfurlExpiry is how long an unfurl is cached when its provider sets
	// no expiry, as urls.unfurl's defaultCacheExpiry.
	unfurlExpiry = time.Hour

	// unfurlErrorExpiry is how long an UnfurlError is cached by default.
	unfurlErrorExpiry = time.Minute

	// providerTimeout bounds the providers' calls for one unfurl, which
	// the request that starts them does not cancel.
	providerTimeout = 30 * time.Second
)

// unfurlPrefix is RedisPrefixHelper.getUnfurlPrefix: the prefix of a
// team's cached unfurls.
func unfurlPrefix(teamID string) string { return "unfurl:" + teamID + ":" }

// unfurlClears counts the clears of each team's cached unfurls, so that an
// unfurl that started before a clear is not cached after it.
var unfurlClears = struct {
	sync.Mutex
	teams map[string]uint64
}{teams: map[string]uint64{}}

// clearCount returns how many times the team's unfurls were cleared.
func clearCount(teamID string) uint64 {
	unfurlClears.Lock()
	defer unfurlClears.Unlock()
	return unfurlClears.teams[teamID]
}

// clearUnfurls drops the team's cached unfurls, or only the user's when
// userID is set. Either counts as a clear of the team's.
func clearUnfurls(teamID, userID string) {
	unfurlClears.Lock()
	unfurlClears.teams[teamID]++
	unfurlClears.Unlock()
	prefix := unfurlPrefix(teamID)
	if userID != "" {
		prefix += userID + ":"
	}
	cache.Default.Clear(prefix)
}

// clearUnfurlsOnChange drops cached unfurls, which may be stale, when an
// integration is created or deleted, or its authentication or settings
// change: the team's for an embed integration, as
// IntegrationCreatedProcessor and IntegrationDeletedProcessor do, and the
// user's for a linked account, such as Figma's, so that linking one shows
// the files it opens at once. Node keeps a user's unfurls then.
func clearUnfurlsOnChange(app core.App) {
	clearStale := func(e *core.RecordEvent) error {
		switch e.Record.GetString("type") {
		case policy.IntegrationTypeEmbed:
			clearUnfurls(e.Record.GetString("teamId"), "")
		case policy.IntegrationTypeLinkedAccount:
			clearUnfurls(e.Record.GetString("teamId"), e.Record.GetString("userId"))
		}
		return e.Next()
	}
	app.OnRecordAfterCreateSuccess(integrations.Collection).BindFunc(clearStale)
	app.OnRecordAfterDeleteSuccess(integrations.Collection).BindFunc(clearStale)
	app.OnRecordAfterUpdateSuccess(integrations.Collection).BindFunc(func(e *core.RecordEvent) error {
		// integrations.delete marks the integration deleted, and the GitLab
		// and Gitea callbacks complete the integration their connect made
		// (IntegrationCreatedProcessor in Node): either changes what the
		// providers answer.
		//
		// A linked account's settings only describe the account, such as
		// its avatar, which the copy of it rewrites.
		fields := []string{"deletedAt", "authenticationId", "settings"}
		if e.Record.GetString("type") == policy.IntegrationTypeLinkedAccount {
			fields = fields[:2]
		}
		was := e.Record.Original()
		for _, field := range fields {
			if e.Record.GetString(field) != was.GetString(field) {
				return clearStale(e)
			}
		}
		return e.Next()
	})
}

// external unfurls an external URL with the first provider that knows it,
// presented and cached per user for the provider's expiry. It returns nil
// when no provider unfurls the URL, or the provider failed to. The unfurl
// is shared with other requests, so it must not be changed.
func (u *unfurler) external(ctx context.Context, app core.App, actor *policy.Actor, url string) (Unfurl, error) {
	// The key holds a hash of url, so that a long one is not kept in
	// memory.
	teamID := actor.TeamID()
	sum := sha256.Sum256([]byte(url))
	key := unfurlPrefix(teamID) + actor.ID() + ":" + hex.EncodeToString(sum[:])

	unfurl, _, err := cache.GetOrSetTTL(cache.Default, key, func() (Unfurl, time.Duration, bool, error) {
		cleared := clearCount(teamID)
		unfurl, ttl, ok, err := u.ask(ctx, app, actor, url)

		// An unfurl that a clear of the team's unfurls overtook may be
		// stale, so it is returned but not cached.
		return unfurl, ttl, ok && clearCount(teamID) == cleared, err
	})
	return unfurl, err
}

// ask asks the providers in turn for the unfurl of url. It returns the
// presented unfurl, or nil for an UnfurlError, with how long to cache it,
// and ok false when no provider knows url.
func (u *unfurler) ask(ctx context.Context, app core.App, actor *policy.Actor, url string) (unfurl Unfurl, ttl time.Duration, ok bool, err error) {
	// The result is shared and stored, so a provider's request is not
	// canceled with the request that starts it, only after a timeout.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), providerTimeout)
	defer cancel()
	for _, p := range u.providers {
		unfurl, err := p.Unfurl(ctx, app, url, actor)
		var unfurlErr *UnfurlError
		switch {
		case errors.As(err, &unfurlErr):
			var expiry time.Duration
			if unfurlErr != nil {
				expiry = unfurlErr.CacheExpiry
			}
			return nil, orDefault(expiry, unfurlErrorExpiry), true, nil
		case err != nil:
			return nil, 0, false, err
		case unfurl != nil:
			return present.UnfurlExternal(unfurl), orDefault(p.CacheExpiry, unfurlExpiry), true, nil
		}
	}
	return nil, 0, false, nil
}

// orDefault returns d, or def when d is not positive.
func orDefault(d, def time.Duration) time.Duration {
	if d <= 0 {
		return def
	}
	return d
}
