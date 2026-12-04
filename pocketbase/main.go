package main

import (
	"log"
	"slices"

	"ganigeorgiev.com/pocketbase/pocketbase"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/plugins/migratecmd"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/osutils"

	"github.com/milesibastos/outline/pocketbase/checks"
	"github.com/milesibastos/outline/pocketbase/internal/accessrequests"
	"github.com/milesibastos/outline/pocketbase/internal/activity"
	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/avatars"
	"github.com/milesibastos/outline/pocketbase/internal/batch"
	"github.com/milesibastos/outline/pocketbase/internal/cleanup"
	"github.com/milesibastos/outline/pocketbase/internal/collab"
	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/comments"
	"github.com/milesibastos/outline/pocketbase/internal/developer"
	"github.com/milesibastos/outline/pocketbase/internal/documents"
	"github.com/milesibastos/outline/pocketbase/internal/emojis"
	"github.com/milesibastos/outline/pocketbase/internal/env"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/figma"
	"github.com/milesibastos/outline/pocketbase/internal/fileoperations"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/gitea"
	"github.com/milesibastos/outline/pocketbase/internal/github"
	"github.com/milesibastos/outline/pocketbase/internal/gitlab"
	"github.com/milesibastos/outline/pocketbase/internal/groups"
	"github.com/milesibastos/outline/pocketbase/internal/groupsync"
	"github.com/milesibastos/outline/pocketbase/internal/iframely"
	"github.com/milesibastos/outline/pocketbase/internal/imports"
	"github.com/milesibastos/outline/pocketbase/internal/integrations"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/kv"
	"github.com/milesibastos/outline/pocketbase/internal/linear"
	"github.com/milesibastos/outline/pocketbase/internal/links"
	"github.com/milesibastos/outline/pocketbase/internal/mail"
	"github.com/milesibastos/outline/pocketbase/internal/mcp"
	"github.com/milesibastos/outline/pocketbase/internal/notifications"
	"github.com/milesibastos/outline/pocketbase/internal/notion"
	"github.com/milesibastos/outline/pocketbase/internal/oauth"
	"github.com/milesibastos/outline/pocketbase/internal/onboarding"
	"github.com/milesibastos/outline/pocketbase/internal/pgimport"
	"github.com/milesibastos/outline/pocketbase/internal/realtime"
	"github.com/milesibastos/outline/pocketbase/internal/relationships"
	"github.com/milesibastos/outline/pocketbase/internal/repo"
	"github.com/milesibastos/outline/pocketbase/internal/revisions"
	"github.com/milesibastos/outline/pocketbase/internal/searches"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/shares"
	"github.com/milesibastos/outline/pocketbase/internal/slack"
	"github.com/milesibastos/outline/pocketbase/internal/stars"
	"github.com/milesibastos/outline/pocketbase/internal/suggestions"
	"github.com/milesibastos/outline/pocketbase/internal/teams"
	"github.com/milesibastos/outline/pocketbase/internal/users"
	"github.com/milesibastos/outline/pocketbase/internal/views"
	"github.com/milesibastos/outline/pocketbase/internal/web"
	"github.com/milesibastos/outline/pocketbase/internal/webhooks"
	_ "github.com/milesibastos/outline/pocketbase/migrations"
	"github.com/milesibastos/outline/pocketbase/records"
)

func main() {
	app := pocketbase.New()

	// Enforce the CHECK constraints of Outline's schema, which collections
	// cannot express.
	checks.Register(app)

	// New records get one createdAt and updatedAt, as in Sequelize, and
	// cascaded deletes run without the deleted record's actor and audit
	// options, as Postgres' ON DELETE CASCADE does.
	records.Register(app)

	// Automigrate only while running through "go run", so collection changes
	// made in the dashboard during development are written as migrations.
	migratecmd.MustRegister(app, app.RootCmd, migratecmd.Config{
		Automigrate: osutils.IsProbablyGoRun(),
	})

	// Background jobs and cron tasks run from SQLite (_jobs) and short-lived
	// keys live in _kv, in place of Bull and Redis.
	queue := jobs.Register(app, jobs.ConfigFromEnv())
	kv.Register(app)

	mail.Register(app, queue)

	authConfig := auth.ConfigFromEnv()
	webConfig := web.ConfigFromEnv(authConfig)
	authConfig.Welcome = onboarding.Register(app, onboarding.Config{AppName: authConfig.AppName, Root: webConfig.RootDir()})
	auth.Register(app, authConfig, queue)
	auth.RegisterTasks(queue, authConfig)

	// No sign-in provider here supports group sync yet (GroupSyncProvider).
	groupsync.RegisterTasks(queue, authConfig.SecretKey, nil)
	filesConfig := files.ConfigFromEnv()
	storage := files.RegisterWithConfig(app, filesConfig)
	files.RegisterTasks(queue)
	avatars.Register(queue, filesConfig, storage)
	cleanup.Register(queue, cleanup.Config{Storage: storage, Auth: authConfig, Popularity: cleanup.PopularityConfigFromEnv()})
	collabConfig := collab.ConfigFromEnv(authConfig)
	collabConfig.Publisher = queue
	collab.Register(app, collabConfig)

	// Stars, pins and reactions: their hooks and audit events, which are
	// queued for event processors in the same transaction.
	repo.RegisterHooks(app, queue)

	// The API endpoint groups share one sidecar client, job queue and event
	// publisher, and their writes are audited once.
	deps := service.Deps{
		Auth: authConfig, SecretKey: env.Get("SECRET_KEY"), Jobs: queue, Events: queue,
		Files: &filesConfig, Storage: storage,
	}.WithDefaults(app)
	events.Register(app, deps.Events, slices.Concat(collections.Audited, documents.Audited, fileoperations.Audited, views.Audited, emojis.Audited, groups.Audited, comments.Audited, integrations.Audited, webhooks.Audited, notifications.Audited, oauth.Audited, auth.Audited)...)
	collections.Register(app, deps)
	documents.Register(app, deps)
	fileoperations.Register(app, deps)
	imports.Register(app, deps)
	notionConfig := notion.ConfigFromEnv()
	notion.Register(app, deps, notionConfig)
	imports.RegisterTasks(app, queue, deps, imports.NotionImporter(notionConfig))
	documents.RegisterTasks(queue)
	documents.RegisterProcessors(queue, deps)
	fileoperations.RegisterTasks(queue, deps, documents.ExportWriters(deps))
	views.Register(app, deps)
	searches.Register(app, deps)
	relationships.Register(app, deps)
	relationships.RegisterTasks(queue, deps)
	emojis.Register(app, deps, filesConfig)
	activity.Register(app, deps)
	githubPlugin, err := github.Register(app, deps, queue, github.ConfigFromEnv())
	if err != nil {
		log.Fatal(err)
	}
	gitlabPlugin := gitlab.Register(app, deps, queue, gitlab.ConfigFromEnv())
	giteaPlugin := gitea.Register(app, deps, gitea.Config{})
	linearPlugin := linear.Register(app, deps, linear.ConfigFromEnv())
	figmaPlugin := figma.Register(app, deps, figma.ConfigFromEnv(webConfig.CDNURL))
	integrations.RegisterLogoTask(queue, files.NewCreator(app, filesConfig, storage), deps.SecretKey)

	// Unfurl providers, in the plugins' order; Iframely goes last.
	links.Register(app, deps, filesConfig, figmaPlugin.UnfurlProvider(), githubPlugin.UnfurlProvider(), gitlabPlugin.UnfurlProvider(), giteaPlugin.UnfurlProvider(), linearPlugin.UnfurlProvider(), iframely.Provider(iframely.ConfigFromEnv(webConfig.CDNURL)))
	revisions.Register(app, deps)
	revisions.RegisterTasks(app, queue, deps)
	collab.RegisterTasks(app, queue, deps)
	users.Register(app, deps)
	users.RegisterTasks(queue, authConfig)
	groups.Register(app, deps)
	notifications.Register(app, deps)
	notifications.RegisterTasks(queue, deps)
	renderer, ok := deps.Content.(mail.Renderer)
	if !ok {
		log.Fatal("the content converter cannot render email snippets")
	}
	if err := mail.UsePreviews(app, mail.Previews{Content: renderer, SignURL: filesConfig.SignedURL}); err != nil {
		log.Fatal(err)
	}
	integrations.Register(app, deps)
	slack.Register(app, deps, queue, slack.ConfigFromEnv())
	integrations.RegisterTasks(queue, githubPlugin.Integrations(), gitlabPlugin.Integrations(), giteaPlugin.Integrations(), linearPlugin.Integrations())
	webhooks.Register(app, deps)
	webhooks.RegisterTasks(queue, deps, webhooks.DeliveryConfigFromEnv())
	developer.Register(app, deps, env.Get("NODE_ENV"))
	stars.Register(app, deps)
	shares.Register(app, deps, shares.ConfigFromEnv())
	shares.RegisterTasks(queue, deps.Auth)
	teams.Register(app, deps)
	teams.RegisterTasks(queue)
	accessrequests.Register(app, deps)
	comments.Register(app, deps)
	suggestions.Register(app, deps)
	batch.Register(app, deps)
	realtime.Register(app, queue, deps)
	collab.RegisterProcessor(queue, deps.Collab)
	oauthConfig := oauth.ConfigFromEnv()
	oauthConfig.Storage = storage
	oauth.Register(app, deps, oauthConfig, queue)
	mcp.Register(app, deps, filesConfig)
	webConfig.Content = deps.Content
	web.Register(app, webConfig)

	// HTTPS with SSL_KEY and SSL_CERT, unless serve obtains certificates
	// itself.
	web.RegisterSSL(app, webConfig, func() bool { return servesHTTPS(app) })

	// Every request counts against RATE_LIMITER_REQUESTS per window, except
	// on the routes with their own limit.
	rateLimit := api.DefaultRateLimit(api.RateLimits(), auth.RateLimitIdentifiers(authConfig))
	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		se.Router.Bind(rateLimit)
		api.AllowOutlineTokens(se.Router)
		return se.Next()
	})

	// Copies an existing Outline Postgres database into this one.
	app.RootCmd.AddCommand(pgimport.NewCommand(app))

	if err := app.Start(); err != nil {
		log.Fatal(err)
	}
}

// servesHTTPS reports whether serve was given --https or domains, for which
// PocketBase obtains certificates itself (Let's Encrypt).
func servesHTTPS(app *pocketbase.PocketBase) bool {
	cmd, _, err := app.RootCmd.Find([]string{"serve"})
	if err != nil || cmd.Name() != "serve" {
		return false
	}
	f := cmd.Flags().Lookup("https")
	return (f != nil && f.Value.String() != "") || cmd.Flags().NArg() > 0
}
