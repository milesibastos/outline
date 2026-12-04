package integrations

import (
	"context"
	"database/sql"
	"errors"
	"slices"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
)

// Plugin is what a service's plugin gives the integration processors.
type Plugin struct {
	// Service is the integrations' service (IntegrationService).
	Service string

	// Uninstall is the plugin's uninstall hook (Hook.Uninstall), which
	// revokes what the plugin set up for an integration with the service,
	// such as an app installation. It runs before the integration is
	// destroyed.
	Uninstall func(ctx context.Context, app core.App, integration *core.Record) error

	// FetchSources lists the issue sources of an embed integration, such
	// as its repositories (BaseIssueProvider.fetchSources).
	FetchSources func(ctx context.Context, app core.App, integration *core.Record) ([]IssueSource, error)
}

// IssueSource is IssueSource in shared/schema.ts: where an integration's
// issues come from, kept in the integration's issueSources.
type IssueSource struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Owner   Owner  `json:"owner"`
	Service string `json:"service"`
}

// Owner is the account that owns an issue source.
type Owner struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// cacheSourcesProps are the props of CacheIssueSourcesTask.
type cacheSourcesProps struct {
	IntegrationID string `json:"integrationId"`
}

// JobKey runs one CacheIssueSourcesTask per integration at a time.
func (p cacheSourcesProps) JobKey() string { return "cache-issue-sources:" + p.IntegrationID }

// RegisterTasks registers the integration processors for the plugins that
// are on; nil plugins are left out.
//
//   - IntegrationCreatedProcessor caches the issue sources of a new embed
//     integration with CacheIssueSourcesTask.
//   - IntegrationDeletedProcessor: integrations.delete only marks an
//     integration deleted, and the processor then runs the plugins'
//     uninstall hooks and destroys it with its authentication, so the
//     service's tokens are not kept.
func RegisterTasks(q *jobs.Queue, plugins ...*Plugin) {
	byService := map[string]*Plugin{}
	for _, p := range plugins {
		if p != nil {
			byService[p.Service] = p
		}
	}

	cacheSources := jobs.Define(q, "CacheIssueSourcesTask", jobs.TaskOptions{}, func(ctx context.Context, app core.App, props cacheSourcesProps) error {
		return cacheIssueSources(ctx, app, byService, props.IntegrationID)
	})

	// Only plugins with issue sources have anything to cache.
	hasSources := slices.ContainsFunc(plugins, func(p *Plugin) bool { return p != nil && p.FetchSources != nil })
	q.ProcessorIf("IntegrationCreatedProcessor", []string{"integrations.create"}, func(core.App, events.Event) bool { return hasSources }, func(ctx context.Context, app core.App, ev events.Event) error {
		rec, err := find(app, ev.ModelID)
		if err != nil || rec == nil || rec.GetString("type") != policy.IntegrationTypeEmbed {
			return err
		}
		return cacheSources.Schedule(app, cacheSourcesProps{IntegrationID: rec.Id})
	})

	q.Processor("IntegrationDeletedProcessor", []string{"integrations.delete"}, func(ctx context.Context, app core.App, ev events.Event) error {
		rec, err := find(app, ev.ModelID)
		if err != nil || rec == nil {
			// Already destroyed when nil.
			return err
		}
		if p := byService[rec.GetString("service")]; p != nil && p.Uninstall != nil {
			if err := p.Uninstall(ctx, app, rec); err != nil {
				return err
			}
		}
		return destroy(app, rec)
	})
}

// find returns the integration, deleted or not, or nil when there is none.
func find(app core.App, id string) (*core.Record, error) {
	rec, err := app.FindRecordById(Collection, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return rec, err
}

// cacheIssueSources is CacheIssueSourcesTask: it stores the sources the
// integration's plugin lists in the integration.
func cacheIssueSources(ctx context.Context, app core.App, plugins map[string]*Plugin, id string) error {
	rec, err := find(app, id)
	if err != nil || rec == nil || rec.GetString("deletedAt") != "" {
		return err
	}
	p := plugins[rec.GetString("service")]
	if p == nil || p.FetchSources == nil {
		return nil
	}
	sources, err := p.FetchSources(ctx, app, rec)
	if err != nil {
		return err
	}
	return UpdateIssueSources(app, id, func([]IssueSource) []IssueSource { return sources })
}

// UpdateIssueSources changes an integration's issue sources in a
// transaction, reading them again first. It does nothing when the
// integration is gone or the sources stay the same.
func UpdateIssueSources(app core.App, id string, change func([]IssueSource) []IssueSource) error {
	return app.RunInTransaction(func(tx core.App) error {
		rec, err := find(tx, id)
		if err != nil || rec == nil {
			return err
		}
		var sources []IssueSource
		_ = rec.UnmarshalJSONField("issueSources", &sources)

		// change may edit the sources in place. Sources fetched for the
		// first time are stored even when there are none, as [].
		before := slices.Clone(sources)
		changed := change(sources)
		if slices.Equal(before, changed) && (before == nil) == (changed == nil) {
			return nil
		}
		rec.Set("issueSources", changed)
		return tx.Save(rec)
	})
}

// destroy deletes an integration and its authentication for good, as
// integration.destroy({ force: true }) does with the
// destoryIntegrationAuthentications hook. It writes no audit event.
func destroy(app core.App, integration *core.Record) error {
	return app.RunInTransaction(func(tx core.App) error {
		if err := tx.Delete(integration); err != nil {
			return err
		}
		id := integration.GetString("authenticationId")
		if id == "" {
			return nil
		}
		authn, err := tx.FindRecordById(AuthenticationsCollection, id)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		return tx.Delete(authn)
	})
}
