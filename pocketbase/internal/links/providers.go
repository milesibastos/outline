package links

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/pocketbase/pocketbase/core"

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

	// CacheExpiry is how long an unfurl is cached, an hour when it is 0.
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

// The cache expiries of unfurls: an unfurl of a provider without its own
// expiry (urls.unfurl's defaultCacheExpiry), and an UnfurlError without
// one.
const (
	unfurlExpiry      = time.Hour
	unfurlErrorExpiry = time.Minute
)

// unfurlPrefix is RedisPrefixHelper.getUnfurlPrefix: the prefix of a
// team's cached unfurls.
func unfurlPrefix(teamID string) string { return "unfurl:" + teamID + ":" }

// unfurlGenerations counts how often each team's unfurls were cleared, so
// that an unfurl that was being made when they were is not cached after.
var unfurlGenerations = struct {
	sync.Mutex
	teams map[string]uint64
}{teams: map[string]uint64{}}

// unfurlGeneration is how often the team's unfurls were cleared.
func unfurlGeneration(teamID string) uint64 {
	unfurlGenerations.Lock()
	defer unfurlGenerations.Unlock()
	return unfurlGenerations.teams[teamID]
}

// clearUnfurls drops the team's cached unfurls, and those being made.
func clearUnfurls(teamID string) {
	unfurlGenerations.Lock()
	unfurlGenerations.teams[teamID]++
	unfurlGenerations.Unlock()
	cache.Default.Clear(unfurlPrefix(teamID))
}

// clearUnfurlsOnChange drops a team's cached unfurls, which may be stale,
// when an embed integration is created or deleted, as
// IntegrationCreatedProcessor and IntegrationDeletedProcessor do.
func clearUnfurlsOnChange(app core.App) {
	clearEmbed := func(e *core.RecordEvent) error {
		if e.Record.GetString("type") == policy.IntegrationTypeEmbed {
			clearUnfurls(e.Record.GetString("teamId"))
		}
		return e.Next()
	}
	app.OnRecordAfterCreateSuccess(integrations.Collection).BindFunc(clearEmbed)
	app.OnRecordAfterDeleteSuccess(integrations.Collection).BindFunc(clearEmbed)
	app.OnRecordAfterUpdateSuccess(integrations.Collection).BindFunc(func(e *core.RecordEvent) error {
		// integrations.delete marks the integration deleted.
		if e.Record.GetString("deletedAt") != "" && e.Record.Original().GetString("deletedAt") == "" {
			return clearEmbed(e)
		}
		return e.Next()
	})
}

// external unfurls an external URL with the first provider that knows it,
// presented and cached per user for the provider's expiry. It returns nil
// when no provider unfurls the URL, or the provider failed to.
func (u *unfurler) external(ctx context.Context, app core.App, actor *policy.Actor, url string) (Unfurl, error) {
	// The key holds a hash of url, so that a long one is not kept in
	// memory.
	sum := sha256.Sum256([]byte(url))
	key := unfurlPrefix(actor.TeamID()) + actor.ID() + ":" + hex.EncodeToString(sum[:])

	// The result is shared and stored, so a provider's request is not
	// canceled with the request that starts it.
	ctx = context.WithoutCancel(ctx)
	unfurl, _, err := cache.GetOrSetTTL(cache.Default, key, func() (Unfurl, time.Duration, bool, error) {
		generation := unfurlGeneration(actor.TeamID())
		unfurl, expiry, ok, err := u.unfurlExternal(ctx, app, actor, url)

		// An unfurl made while the team's unfurls were cleared, such as
		// with an integration that was just removed, is not kept.
		if ok && unfurlGeneration(actor.TeamID()) != generation {
			ok = false
		}
		return unfurl, expiry, ok, err
	})
	return unfurl, err
}

// unfurlExternal asks the providers in turn, and returns the unfurl of the
// first that knows url, how long it is cached, and whether one did.
func (u *unfurler) unfurlExternal(ctx context.Context, app core.App, actor *policy.Actor, url string) (Unfurl, time.Duration, bool, error) {
	for _, p := range u.providers {
		unfurl, err := p.Unfurl(ctx, app, url, actor)
		var unfurlErr *UnfurlError
		switch {
		case errors.As(err, &unfurlErr):
			return nil, cmp.Or(unfurlErr.CacheExpiry, unfurlErrorExpiry), true, nil
		case err != nil:
			return nil, 0, false, err
		case unfurl != nil:
			return present.UnfurlExternal(unfurl), cmp.Or(p.CacheExpiry, unfurlExpiry), true, nil
		}
	}
	return nil, 0, false, nil
}
