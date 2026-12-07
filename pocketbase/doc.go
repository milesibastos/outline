/*
Command outline-pocketbase is the Go rewrite of Outline's server, built on
PocketBase (https://pocketbase.io, v0.43; see Upgrading PocketBase). It
answers Outline's API and serves the web app with one SQLite database and
no Postgres or Redis, next to the Node collaboration sidecar (see
Collaboration). How the fork differs from upstream Outline is in
docs/fork at the repository root.

	go run . serve    # http://127.0.0.1:8090/_/
	go test ./...

The server reads Outline's environment variables. As in Outline, a
variable that is not set can be read from a file, a Docker secret for
instance: SECRET_KEY_FILE=/run/secrets/secret_key stands in for SECRET_KEY
(internal/env). An SSL_CERT_FILE that holds PEM is OpenSSL's CA bundle and
does not set SSL_CERT.

# Layout

  - main.go: the PocketBase app.
  - Dockerfile, docker-compose.yml, .env.sample: the deploy; see Deploying
    below.
  - migrations/: Go migrations. 1764612000_outline_schema.go imports
    outline_collections.json, which holds all 41 Outline tables.
    1764612100_outline_search.go adds the SQLite FTS5 search indexes,
    1764613000_unique_stars_pins_reactions.go unique indexes for stars, pins
    and reactions, 1764700000_accounts.go the accounts auth collection
    for sign-in, 1764710000_attachments_key_index.go an index for file
    lookups by storage key, 1764720500_jobs_kv.go the _jobs and _kv
    system collections, 1764740000_cleanup_indexes.go the indexes the
    cleanup cron tasks query by, and 1764740100_insights_indexes.go the
    indexes the document insights rollups query by.
  - records/: records.New, which creates records with Outline's column
    defaults, from records/defaults.json.
  - internal/env/: environment variables, with *_FILE secrets.
  - internal/auth/: sign-in through PocketBase auth; see Sign-in below.
  - internal/mail/: emails through PocketBase's mailer; see Email below.
  - internal/api/: Outline's API error ids and response envelope, shared by
    ported endpoints (api.Envelope middleware, api.OK), plus CSRF and rate
    limit middleware.
  - internal/files/: file storage and the attachments.* / files.* endpoints;
    see File storage below.
  - internal/repo/, internal/events/, internal/reqctx/,
    internal/fractional/: data access for stars, pins and reactions, with
    their hooks and audit events; see docs/data-access-spike.md.
  - internal/jobs/: background jobs, event processors and cron tasks on
    SQLite, in place of Bull and Redis; see the package doc.
  - internal/kv/: short-lived keys on SQLite (email verification codes,
    logout tokens), in place of Redis keys.
  - internal/cache/: in-memory cache with expiry, in place of CacheHelper.
    Redis locks (MutexLock) have no port: one process owns the database, so
    a transaction or a job key does their work.
  - internal/cleanup/: housekeeping cron tasks: pruning old rows, failing
    stuck imports and exports, emptying the trash after 30 days, destroying
    deleted workspaces, document insights and popularity scores, and invite
    reminders.
  - internal/policy/: Outline's collection and document policies, with the
    membership ids that grant each ability; see Policies below.
  - internal/present/: the Node presenters for users, collections,
    documents, memberships and groups.
  - internal/content/: the content conversions served by the Node sidecar
    (markdown, ProseMirror, Y.js), its HTTP client and a test stub.
  - internal/collab/: the internal routes the Node collaboration sidecar
    uses to authorize connections and store documents, and the proxy for
    /collaboration WebSockets; see Collaboration below.
  - internal/urls/: slugs, urlIds and frontend paths of documents and
    collections, matching the Node server's.
  - internal/service/: what the ported endpoint groups share: their
    dependencies (sidecar, job queue, event publisher) and the request
    context (actor, audited writes, presenter).
  - internal/collections/, internal/documents/: the collections.* and
    documents.* endpoints; see API endpoints below.
  - internal/imports/: the imports.* endpoints, the Import model's rule
    of one running import per workspace, and the processor and tasks that
    read an import's source a few pages at a time and save it (JSON
    exports, zips of markdown files, OKF exports or Slab exports, and Notion
    workspaces).
  - internal/views/, internal/searches/, internal/relationships/: the
    views.*, searches.* and relationships.* endpoints, and
    BacklinksProcessor, which stores a published document's links and
    mentions of other documents of its team as backlinks.
  - internal/emojis/: the emojis.* endpoints (custom emojis), and
    internal/shares/ what they need of public shares.
  - internal/activity/: the events.list endpoint (activity stream and
    audit log).
  - internal/links/: the urls.* endpoints (embed checks, custom domain
    validation, link unfurls). Plugins unfurl external URLs through
    links.UnfurlProvider.
  - internal/iframely/: the Iframely plugin, which unfurls any other
    external URL.
  - internal/revisions/: document revisions: the Revision model queries,
    the revisions.* endpoints, and the processors that make revisions
    (DebounceProcessor, RevisionsProcessor).
  - internal/oauth/: Outline's OAuth provider for third-party apps and MCP
    clients; see the package doc.
  - internal/integrations/: the integrations.* endpoints.
  - internal/onboarding/: the Welcome collection of a new workspace.
  - internal/webhooks/: the webhooks plugin; see the package doc.
  - internal/mcp/: the MCP server at /mcp, for AI clients; see the package
    doc.
  - internal/slack/: the Slack plugin (slack.post, the hooks and
    SlackProcessor); sign-in with Slack is in internal/auth.
  - internal/github/: the GitHub plugin (installing the GitHub app, its
    webhooks, the repositories it reaches and unfurling issues, pull
    requests and projects); plugins give the integration
    processors their uninstall hook and issue sources as an
    integrations.Plugin.
  - internal/gitlab/: the GitLab plugin (connecting gitlab.com or a
    self-hosted instance, its system hooks, the projects it reaches and
    unfurling issues, epics, merge requests and projects).
  - internal/gitea/: the Gitea plugin (connecting an instance, the
    repositories it reaches and unfurling issues, pull requests and
    repositories). integrations.OAuthCallback, APIClient and
    PendingAuthentication are what the self-hosted plugins share.
  - internal/linear/: the Linear plugin (connecting a workspace, unfurling
    issues and projects, revoking the token on uninstall). The workspace
    logo is copied by integrations.RegisterLogoTask (UploadIntegrationLogoTask).
  - internal/figma/: the Figma plugin (linking a user's Figma account and
    unfurling the files it can open).
  - internal/notion/: the Notion plugin (connecting a workspace for an
    import, and the paced, retried client of Notion's API that the
    importer in internal/imports reads it with). The sidecar converts the
    pages' blocks (notion.toProsemirror).
  - internal/vault/: encrypted columns, as Outline's @Encrypted decorator.
  - internal/developer/: the development-only developer.* endpoints, which
    create sample users and notifications when NODE_ENV is development.
  - internal/fetch/: HTTP client for user supplied URLs that blocks private
    addresses (server/utils/fetch.ts), honouring ALLOWED_PRIVATE_IP_ADDRESSES.
  - internal/web/: serves the web app (the client build, assets, locales,
    robots.txt) with window.env and the Content Security Policy.
  - internal/users/: the users.* and userMemberships.* endpoints and the
    User model's role change hooks.
  - internal/groups/: the groups.* and groupMemberships.* endpoints; see
    the package doc.
  - internal/groupsync/: SyncUserGroupsTask, which syncs a user's group
    memberships from their sign-in provider, for providers that implement
    groupsync.Provider. ValidateSSOAccessTask, which re-checks a session's
    access with the providers and schedules it, is in internal/auth.
  - internal/userauth/: the encrypted provider tokens of
    user_authentications; read and write them only through it.
  - internal/notifications/: the notifications.* and subscriptions.*
    endpoints, the unsubscribe and tracking links in emails, and the
    processors that create notifications and subscriptions from events
    and revoke notifications when their recipient loses access.
  - internal/stars/: the stars.* and pins.* endpoints, on internal/repo.
  - internal/shares/: the shares.* endpoints, public links to documents and
    collections; see the package doc.
  - internal/teams/: the teams.*, installation.* and
    authenticationProviders.* endpoints; see the package doc.
  - internal/accessrequests/: the accessRequests.* endpoints.
  - internal/comments/: the comments.* and reactions.* endpoints.
  - internal/suggestions/: suggestions.mention.
  - internal/batch/: the batch endpoint, which runs several allowlisted API
    calls through the router in one request.
  - internal/filter/: Outline's "filters" DSL for list endpoints, validated
    against a field allowlist and turned into a where clause.
  - internal/realtime/: live updates over PocketBase realtime (SSE), in place
    of socket.io and WebsocketsProcessor.
  - internal/testutil/: a migrated app, record helpers and an API client
    for tests.
  - internal/pgimport/: the import-postgres command, which copies an
    existing Outline Postgres database into PocketBase; see Importing from
    Postgres below.
  - internal/porting/, cmd/upstream/: map.txt says where each Node file is
    ported; "go run ./cmd/upstream" lists the upstream changes to reapply in
    Go. Move a file's rule to ported when you port it.
  - checks/: record validators for Outline's CHECK constraints, which
    collections cannot express.
  - cmd/schemagen/: generates outline_collections.json and
    records/defaults.json from a Postgres database migrated with Outline's
    Sequelize migrations.

# Regenerating the collections

Migrate a Postgres database with "yarn sequelize db:migrate", then:

	go run ./cmd/schemagen -dsn postgres://user@localhost/outline \
	  -out migrations/outline_collections.json -defaults records/defaults.json

The files are only written once every query has succeeded. schemagen logs
the CHECK constraints it finds; add any new one to checks/.

Once the schema starts changing on the Go side, new changes go in new
migrations instead.

# How the schema is mapped

  - Table: base collection with the same name. users replaces PocketBase's
    starter auth collection.
  - View (backlinks, collection_users, collection_groups): dropped. They only
    alias other tables for old code.
  - CHECK constraint: record validator in checks/.
  - Column DEFAULT: value set by records.New.
  - id uuid: id text field holding a uuid. New ids are random v4 uuids.
  - uuid with a single-column foreign key: relation field, with
    cascadeDelete when the key is ON DELETE CASCADE and required when NOT
    NULL. A nullable key without ON DELETE (NO ACTION or RESTRICT) is plain
    uuid text instead, such as the keys of the events audit log.
  - Other uuid: text, max 36.
  - varchar(n) / text: text, max n / 100MB.
  - jsonb, json, arrays: json, max 50MB.
  - bytea (documents.state, encrypted secrets, passkey keys): text, base64
    encoded.
  - Enum: select with the enum's values.
  - createdAt / updatedAt: autodate. records.Register gives a new record
    one timestamp for both, as Sequelize does.
  - Other timestamps, date: date.
  - Integers / floats: number (integers with onlyInt).
  - Boolean: bool. A nullable boolean without a default is json instead,
    so it can hold null: collections.commenting uses null for "the team
    setting applies".
  - tsvector: dropped. FTS5 tables kept up to date by triggers replace it
    (see Search).
  - Composite primary key (group_users): generated id plus a unique index on
    the old key.

Collection and field ids are derived from names, so regenerating is stable.

# Things that behave differently

  - collectionId is renamed outlineCollectionId, because PocketBase reserves
    collectionId on every record. It affects 12 collections.
  - Empty means an empty string, not NULL. PocketBase stores empty text,
    dates and relations as empty strings, so a "deletedAt" IS NULL check
    becomes a comparison with the empty string. Unique indexes skip rows
    where a nullable column is empty, matching Postgres, where NULLs never
    collide.
  - NOT NULL is only enforced on relations. PocketBase's required on a text,
    number or bool means non-empty, non-zero or true.
  - Column defaults only apply to records made with records.New. A record
    from core.NewRecord starts with false, 0 or an empty string.
  - Optional foreign keys without ON DELETE do not block deletes. Postgres
    refuses to delete a row that one still points to. PocketBase would clear
    a relation, so these keys are plain uuid text and keep the id of the
    deleted row instead, for example documents.createdById,
    collections.archivedById and shares.revokedById. Check for references
    before deleting.
  - All API rules are locked (superusers only). Outline's permission policies
    will be enforced in Go handlers, not through PocketBase's API.
  - GIN indexes are dropped: teams.previousSubdomains and documents.ownerIds
    have no replacement yet. The search vectors and the trigram index on
    titles are replaced by FTS5 tables (see Search).

# Search

1764612100_outline_search.go replaces Postgres full-text search (the
searchVector columns, their triggers and GIN indexes, and the trigram index
on documents.title) with SQLite FTS5 (https://sqlite.org/fts5.html).

  - documents.searchVector, from title (weight A), previousTitles joined with
    " , " (C) and the first 1,000,000 characters of text (D): the
    _documents_fts(title, previousTitles, text) table.
  - collections.searchVector, from name (A) and description (C): the
    _collections_fts(name, description) table.
  - to_tsvector('english', ...): tokenize='porter unicode61
    remove_diacritics 2', which stems with Porter and folds accents.
  - ts_rank with weights A=1, C=0.2, D=0.1: bm25(_documents_fts, 10.0, 2.0,
    1.0) and bm25(_collections_fts, 10.0, 2.0). Lower is better, so ORDER BY
    ascending.
  - ts_headline: snippet() or highlight().
  - documents_title_idx (gin_trgm_ops) for title ILIKE '%x%': the
    _documents_title_trgm(title) table with tokenize='trigram', which
    LIKE and GLOB use for patterns of 3 or more characters.
  - The documents_tsvectorupdate and atlases_tsvectorupdate triggers: insert,
    delete and update triggers for each FTS5 table. Updates reindex only when
    an indexed column's value changes.

How it fits together, for each searched table:

  - _<table>_search_ids (rid INTEGER PRIMARY KEY, id TEXT UNIQUE) gives each
    record a stable integer rowid. FTS5 needs integer rowids, and the
    implicit rowids of PocketBase's tables (text primary key) can change on
    VACUUM.
  - _<table>_search is a view over that map and the table that shapes the
    indexed text. The FTS5 tables use it as external content, so the text is
    not stored twice and snippet() can read it back.
  - Triggers on the table keep the map and the FTS5 tables in step. They read
    the indexed text with the view's own query, generated from the same Go
    source, but inline rather than through the view: PocketBase drops every
    view while it switches a field between single and multiple values, and
    SQLite would then refuse the change. BEFORE triggers remove the old entry
    while the row still holds it, and AFTER triggers add the new one.
  - Postgres indexed every row, deleted and archived ones included. So does
    this, and queries filter on deletedAt, archivedAt and so on as before.

A document search looks like this:

	SELECT d.*, snippet(_documents_fts, 2, '<b>', '</b>', '…', 20) AS context
	FROM _documents_fts f
	JOIN _documents_search_ids m ON m.rid = f.rowid
	JOIN documents d ON d.id = m.id
	WHERE _documents_fts MATCH {:query}
	  AND d.teamId = {:teamId} AND d.deletedAt = ''
	ORDER BY bm25(_documents_fts, 10.0, 2.0, 1.0)

documents.search and documents.search_titles (internal/documents/search.go)
query these tables like PostgresSearchProvider. Differences from Postgres:

  - Query syntax. to_tsquery and FTS5 MATCH differ (& | ! versus AND OR NOT,
    :* versus *, <-> versus "phrase"). ftsQuery builds the MATCH string from
    user input and quotes each term, as bare FTS5 syntax errors on input
    like foo-bar or a lone double quote. Words must all match, "quoted
    phrases" match as phrases, -word excludes and "or" joins two terms, and
    the last word matches as a prefix unless the whole query is quoted.
    Quoting also lets the tokenizer split identifiers such as
    config.ws_value into a phrase, which Outline matches as literal text
    instead. As in Outline, quoted phrases and URLs must also appear as
    literal text, and a query that matches nothing is tried again as
    literal text.
  - Ranking. The ranking in results is -bm25 with the popularity boost, so
    higher is better, as ts_rank was, but the values differ.
  - Context. The snippet around the first match is cut from the stored
    Markdown text, where Outline uses the plain text of the content.
  - Letter case. documents.search_titles matches titles through
    _documents_title_trgm, which folds case beyond ASCII, as iLike does;
    queries under 3 characters, and quoted phrases matched as literal text,
    compare with SQLite's lower(), which folds ASCII only.
  - Stop words. Postgres's english configuration drops stop words from the
    index and the query. FTS5 indexes every word, and ftsQuery leaves the
    stop words out of the query as to_tsquery does, so "the config" finds
    what "config" finds, and a query of only stop words matches nothing,
    without the retry as literal text. Quoted phrases keep their stop
    words, which the FTS5 phrase then matches exactly. FTS5 cannot match
    exclusions alone, so "-draft" is only tried as literal text, and in
    "the -draft" the exclusion follows the stop word, which matches the
    documents that have it, where to_tsquery matches every document
    without "draft".
  - Stemming. Porter (FTS5) and Snowball (Postgres) stem a few words
    differently.
  - Accents. Postgres's english configuration keeps accents. FTS5 folds
    them, so "cafe" now also matches "Café".
  - Column filters. title:foo or {title previousTitles}:foo restrict a term
    to columns, as setweight labels could.

Constraints this puts on later migrations:

  - SQLite refuses to drop a column that a trigger or view uses. Dropping
    title, text or previousTitles from documents, or name or description
    from collections, needs this migration's objects dropped and recreated
    first. Renames are fine, as SQLite rewrites the triggers and views.
  - Deleting the documents or collections collection leaves its view, id map
    and FTS5 tables behind, and SQLite then refuses every later ALTER TABLE
    in the database. Drop that collection's search objects first, with its
    downSQL in 1764612100_outline_search.go.
  - To change what is indexed, add a migration that drops and recreates the
    objects (downSQL then upSQL). The last statements rebuild the index from
    existing rows.
  - If an index is ever suspected to be out of step, rebuild it with
    INSERT INTO _documents_fts(_documents_fts) VALUES ('rebuild'), and check
    it with INSERT INTO _documents_fts(_documents_fts, rank) VALUES
    ('integrity-check', 1).

# Policies

internal/policy ports server/policies/collection.ts and document.ts.
LoadCollection and LoadDocument fetch the actor's user and group
memberships, as Outline's withMembership scope does, and CollectionAbility
or DocumentAbility answer for one action. CollectionPolicy and
DocumentPolicy serialize every ability for API responses.

Conditions return what Outline's and/or helpers return, not booleans: an
ability granted by memberships is the list of those membership ids, which
the web app uses to drop abilities when a membership goes away
(PoliciesStore.removeForMembership). Every team is on the Community plan,
as in a self-hosted Outline, so its only entitlement is document owners.

policy.CanReadDocument and CanUpdateDocument take plain records, for the
file routes and the collaboration server.

# API endpoints

Each ported endpoint group binds its routes under /api with the same
middleware as the Node server: the response envelope, a signed-in user,
CSRF for cookie sessions and Outline's rate limits. Request bodies are
read like Koa's: JSON, a form, or the query string of a GET. Links in
emails (notifications.unsubscribe, notifications.pixel, the GET form of
subscriptions.delete) are the exception: a token signed with SECRET_KEY
(internal/urls) replaces the session and CSRF check. Responses keep
the Node shapes: data, policies and pagination, with ProseMirror content
under data for x-api-version 3 and up and markdown otherwise.

main.go builds one service.Deps for every group and registers auditing once
for the collections the groups write (collections.Audited, documents.Audited
and fileoperations.Audited). Pins, which the
groups also delete, are audited by repo.RegisterHooks, so it must be
registered with them; events.Register panics if a collection is registered
twice. Writes go through app.WithContext(ctx).Save with event options on ctx,
so each one is audited like Outline's insertEvent. Model behavior that
every writer needs is a record
hook, such as Collection.onBeforeSave keeping description and content in
step; handlers convert content before their transaction, so no sidecar
call holds SQLite's write lock. Membership events take the
collection's namespace (collections.add_user), and models whose
eventNamespace differs from their table keep Outline's name
(fileOperations.create). Work Outline runs in a queue goes to the job queue
or waits for its event: exports start from fileOperations.create, as in
FileOperationCreatedProcessor.

List endpoints scope documents like Document.findAllWithCtx:
policy.AccessibleDocuments limits them to collections the actor can read
and documents they are a member of, and the default scope hides drafts,
templates and trial imports. Outline's NULL ordering is kept (NULLs last
ascending, first descending), and when the web app sends x-client-version
a page fetches one extra row instead of counting, as paginateQuery does.
documents.info and documents.search also serve a public share's pages
with a shareId, to callers who are not signed in: the share is loaded as
shares.info loads it, and a viewer who cannot read its documents as a
member gets their public form.

The Document model's hooks are record hooks on documents (bindHooks in
internal/documents): every save fills the urlId and version, limits the
title to 100 characters, counts a revision, keeps previousTitles and
collaboratorIds, refuses to nest a document inside its own subtree, removes
the pins of a document being deleted, records owner changes
(documents.add_owner), and keeps the collection's documentStructure in
step: a document leaving it (archived, deleted, unpublished) is removed,
and a new title, icon or color reaches its node. Moves, restores and
publishing place documents in the structure themselves, as they choose the
position. Descendants of an archived, deleted, restored or moved document
are updated in bulk without the save hooks, where Outline saves each one.
Templates share the documents table but are Outline's Template model:
they only get a urlId from these hooks, and the documents.* endpoints do
not find them, nor list them with drafts. The templates.* endpoints and
documents.templatize (internal/documents/templates.go) load them with
policy.LoadTemplates and authorize them with policy.CanTemplate, and their
events are named templates.* and carry no documentId (events.Record).

Hooks on user_permissions and group_permissions copy a
document's membership to its published descendants (sourceId), as
UserMembership and GroupMembership do. DocumentMovedProcessor
(internal/documents/moved.go) rebuilds those copies when a move, a
restore or an unarchive changes a document's place. Unlike Outline, it
skips a move whose changeset changes neither the parent nor publishedAt,
such as a reorder among siblings.

Memberships of collections and documents share one implementation
(collections.SaveMembership and friends, keyed by a Scope): the events take
the collection's or document's namespace (documents.add_user), and only
collections refuse to remove their last manager. Removing a membership
disconnects the affected users from collaboration after the commit
(service.Deps.Disconnect).

documents.create and documents.update send text to the sidecar
(content.Converter.ApplyUpdate) before their transaction. The update
transaction then refuses, with Outline's document_conflict error, to save
text over a document whose state or content changed meanwhile, as well as
a stale lastRevision; editors are told to reload new state after the
commit. Creating from a template (templateId, which the actor must be able
to read) fills in its {date}, {time}, {datetime} and {author} variables in
the sidecar (content.Converter.ApplyTemplate), which formats dates with
Intl in the user's language and its own time zone, as Outline's server
does; sent text, title, icon, color and fullWidth win over the template's.
The collectionId "personal" names the actor's personal collection, which
collections.LoadPersonal (personalCollectionLoader) creates on first use,
inside the new document's transaction, when the workspace allows personal
documents. It is audited as collections.create and managed by its owner,
like every collection that collections.insert saves.

documents.restore with a revisionId on an active document is
Document.restoreFromRevision: the sidecar (content.Converter.RestoreRevision)
turns the revision into content with the editor's trailing paragraph, its
markdown, and, when the document has collaborative state, that state with
the revision applied, before the transaction. The revision's title, icon
and color come back too, and editors reload the new state after the commit.
Outline reads the state under a row lock, so the collaboration server
cannot create its first state from the old content meanwhile; here a
document that changed while the sidecar ran is restored again from its new
state, up to three times, and then refused as a document_conflict.

documents.import (internal/documents/import.go) is DocumentImportTask
run in the request: Outline schedules it on a worker and waits for it,
here the conversion already runs in the sidecar. The file is an upload
(the multipart field, within FILE_STORAGE_IMPORT_MAX_SIZE) or an expiring
import upload named by attachmentId, whose file is removed afterwards. The
sidecar converts it (content.Converter.ConvertImport, documentImporter's first half),
then serializes the content (SerializeImport) to its markdown and Y.js
state, refusing state over maxStateLength. As in documentCreator, the
content is rebuilt from that markdown and the imported state is kept. Any
failure of the import is an invalid_request with its message, as Outline
reports the task's error, except failures that are not the import's own
(the sidecar or storage unreachable, a database error), which are logged
and answered without their details. The request may take 30 minutes, as
files.create, and the sidecar's import calls five minutes each rather than
the client's 30 seconds; as on Outline's worker, the import goes on when
the client goes away. Between the two sidecar calls the Go server copies
the document's external images and videos, and the files of its data:
links, to attachments, as ProsemirrorHelper.replaceImagesWithAttachments
does: content.ImageSources finds them, files.CopyToAttachments downloads
them on the SSRF-safe client of attachments.createFromUrl, ten at a time and
sharing REQUEST_TIMEOUT (files.Config.RequestTimeout) at up to 10 seconds
each, and content.ReplaceImageSources points the document at them. A file
that fails to download keeps its URL. documents.create, documents.update
and comments.create and update copy the images of their Markdown text the
same way, as TextHelper.replaceImagesWithAttachments does: the sidecar
parses the text, files.CopyToAttachments copies its images (only base64
ones on documents.update), and each copied URL is replaced in the text
before it is applied. Node saves the copies in the request's transaction,
so a request that fails before saving the text deletes them. The MCP
create_document and comment tools and the onboarding guides take their
text as sent (documents.WithTextAsSent), as the Node tools and
provisionFirstCollection do not copy images. The sidecar takes bodies up to
50MB, the file base64 encoded, so a file over content.MaxImportSize is
refused before it is read.

The trash (internal/documents/trash.go): documents.delete with permanent
and EmptyTrashTask, which documents.empty_trash schedules, both go through
PermanentlyDelete (documentPermanentDeleter). It detaches the children,
deletes the documents with the rows that cascade from them, and schedules
DeleteAttachmentTask (internal/files) for their attachments unless a
document outside the batch mentions them. Outline looks for a mention in
the search vector; here it is the id as an FTS5 phrase. The empty_trash
event has the workspace as its model, where Outline leaves it empty.

documents.duplicate (internal/documents/duplicate.go) is
documentDuplicator. It assigns every duplicate its id and urlId first,
then rewrites the content in Go (content.RemoveMarks drops comments,
content.ReplaceDocumentReferences points links and mentions of the
duplicated documents at their copies), and asks the sidecar for the
markdown text, all before its transaction. The duplicates are created like
documents.create creates documents (insert in edit.go).

documents.RegisterProcessors (internal/documents/processors.go) ports the
background work that follows collection and document changes. Deleting or
archiving a collection runs CollectionsProcessor: the collection stops
being the team's default, and DetachDraftsFromCollectionTask moves its
drafts out of it (move with no collection), deleted drafts too.
Archiving a document runs DocumentArchivedProcessor, which unstars it for
the actor. collections.duplicate schedules DuplicateCollectionDocumentsTask
(collections.DuplicateDocumentsProps), which runs documentDuplicator once
for all the original's published top-level documents, recursively, so that
links between their trees point at the copies. Unlike Outline, whole trees
are written in transactions of about 100 documents, each saving the
collection's structure once, and the copies' ids derive from the job key
and SECRET_KEY, so a retry makes only the copies that are missing. Copies
written before the last transaction get BacklinksProcessor again at the
end, for links to copies written after their own publish job ran.

documents.export (internal/documents/export.go) picks the format from the
Accept header, as Outline does. Without one it answers the markdown as
JSON; the sidecar writes the markdown (CommonMark) and the HTML. HTML
inlines images of up to 100KB referenced once, and a document with other
attachments is streamed as a zip with them (files.Archive), or as a
TextBundle. signedUrls signs the attachments' URLs in Go
(content.SignAttachmentURLs). With includeChildDocuments it saves an export
file operation (fileoperations.CreateExport) like collections.export.
revisions.export (internal/revisions) shares this code through
documents.ExportRevision. As in Outline, it needs listRevisions and
download on a document that is not deleted, signs no URLs, inlines no
images in HTML, and its TextBundle points at the revision's history page.

internal/fileoperations ports fileOperations.info, list, redirect (GET and
POST) and delete, and FileOperation.createExport. policy.FileOperation
loads an operation's collection and document, deleted ones included, as
the withSource scope does. Reading an export re-checks download access to
its source, and admins cannot read the exports of other users' personal
collections, also after the document moved (options.personalOwnerId).
Deleting removes the file and soft-deletes the record.

The export tasks run from fileOperations.create, which
FileOperationCreatedProcessor turns into the task of the export's format,
as in Outline. internal/fileoperations/exporttasks.go is ExportTask: it
writes the export to a temporary zip, stores it at the operation's key and
notifies the user, publishing fileOperations.update without storing it at
each state change. The writers come from the packages that own the data:
documents.ExportWriters ports ExportDocumentTreeTask for the Markdown,
HTML, TextBundle and OKF zips (internal/documents/exporttasks.go, okf.go)
and ExportJSONTask (json.go). OKF frontmatter is written as js-yaml writes
it (internal/jsyaml). JSON files are compact, as in production, but their
keys are sorted, where Node keeps the order they were set in.
MAXIMUM_EXPORT_SIZE (files.Config.ExportMaxSize) limits the attachments of
a workspace export only when it is set: Outline defaults it to the
machine's memory.

# Sign-in

internal/auth signs people in through PocketBase, while Outline's workspace
rules stay in Go code ported from accountProvisioner.ts. The package doc has
the details.

  - Identity is PocketBase's. The accounts auth collection
    (1764700000_accounts.go) holds one record per person. Provider identities
    are linked in PocketBase's _externalAuths. The OAuth2 providers are
    configured on the collection, either in the dashboard or from the Node
    server's variables (GOOGLE_CLIENT_ID, SLACK_CLIENT_ID, AZURE_CLIENT_ID,
    DISCORD_CLIENT_ID, OIDC_CLIENT_ID, ...), which are saved there at
    startup. PocketBase has no Slack client, and Outline names Microsoft
    "azure", so internal/auth registers clients under those names.
  - Workspaces stay Outline's. users keeps one record per workspace and points
    at its account through users.accountId, because an auth collection cannot
    hold the same email twice. auth.Provision checks which workspace a
    sign-in belongs to, allowed domains, invites, roles and disabled
    providers. It also keeps authentication_providers and
    user_authentications as the Node server does, with the provider's access
    and refresh tokens encrypted under SECRET_KEY: internal/userauth reads
    and writes them. Without a usable SECRET_KEY they are stored in plain
    text.
  - The session is a PocketBase token. After sign-in, the accessToken cookie
    holds the account's PocketBase auth token with a teamId claim, so a
    session only opens the workspace it was issued for. Signing out rotates
    the account's token key. API routes use the auth.RequireUser middleware,
    and auth.CurrentUser returns the workspace user and workspace.
  - API keys ("ol_api_..." bearer tokens, stored hashed in apiKeys) are
    accepted by auth.RequireUser too, within their scope. Routes that change
    how someone signs in bind auth.RequireAppSession so a key cannot reach
    them. apiKeys.create, apiKeys.list and apiKeys.delete manage them.
  - Passkeys (WebAuthn, through go-webauthn) sign in to a workspace with
    passkeysEnabled. user_passkeys stores the credential ID and the COSE
    public key base64url encoded without padding. Ceremony challenges are
    kept in memory for five minutes and consumed before verification.
  - PocketBase's own auth endpoints are closed for accounts, so no sign-in
    skips the workspace rules.
  - auth.info returns the user, workspace, groups, available workspaces and
    their policies. For a session (not an API key) it also returns a
    collaborationToken: the same token with a "collaboration" scope and a 24
    hour lifetime, which the web app hands to the collaboration server. The
    API refuses scoped tokens, as the Node server refuses collaboration JWTs.

The routes keep the Node server's URLs:
GET /auth/{google,slack,azure,discord,oidc},
POST /auth/email with GET and POST /auth/email.callback (magic links and codes),
GET /auth/redirect (desktop app sign-in with a transfer token),
POST /auth/passkeys.{generateRegistrationOptions,verifyRegistration,
generateAuthenticationOptions,verifyAuthentication} with GET /auth/passkey,
POST /api/passkeys.{list,update,delete}, POST /api/apiKeys.{create,list,delete},
GET /auth/{provider}.callback, POST /api/auth.config, POST /api/auth.info
and POST /api/auth.delete.

# Email

internal/mail sends emails through PocketBase's mailer. The Node server's
SMTP_* variables (SMTP_HOST, SMTP_PORT, SMTP_USERNAME, SMTP_PASSWORD,
SMTP_SECURE, SMTP_FROM_EMAIL) are saved on PocketBase's mail settings at
startup, and email is enabled when SMTP is (Outline's EMAIL_ENABLED). Emails
are templates queued as EmailTask jobs; see the package doc.

# Deploying

Dockerfile builds one image from the repository root with the Go server, the
web app (yarn build) and the collaboration sidecar with its production
dependencies. docker-compose.yml runs it as two services, outline (the Go
server, the image's default command) and sidecar (node
build/server/sidecar/index.js), with no Postgres or Redis:

	cd pocketbase && cp .env.sample .env    # then fill it in
	docker compose up -d --build

What the deploy needs to know:

  - Settings are the Node server's variable names, read from .env by both
    services: URL, SECRET_KEY, SIDECAR_SECRET, a sign-in provider or SMTP,
    and the optional ones in the sections above, with the sidecar's
    connection limits. S3 storage, like the other PocketBase settings, is
    set in the dashboard at /_/.
  - The Go server listens on port 3000. The sidecar is only on the compose
    network: the Go server proxies /collaboration to it at SIDECAR_URL. A
    reverse proxy in front of Outline must pass WebSocket upgrades for
    /collaboration and must not buffer /api/realtime (SSE).
  - Without a reverse proxy, the server terminates HTTPS on port 3000 when
    SSL_KEY and SSL_CERT (base64 PEM) are set, or when private.key (or
    private.pem) and public.cert (or public.pem) are in /opt/outline, as
    the Node server does (internal/web/ssl.go). PocketBase's own Let's
    Encrypt certificates (serve --https or serve DOMAIN) take precedence.
  - Behind a reverse proxy, set the header it sends the client's address in
    (such as X-Forwarded-For) as a trusted proxy header in the dashboard's
    application settings, and do not publish port 3000 past the proxy.
    Without it every request comes from the proxy's address, so all users
    share the sign-in rate limits and the sidecar's collaboration throttle,
    which bans the address for five minutes once it opens more than
    RATE_LIMITER_COLLABORATION_REQUESTS connections (50) a minute.
  - Everything the server keeps is in the outline-data volume, PocketBase's
    pb_data under the working directory (/opt/outline/pb_data): data.db and
    auxiliary.db (SQLite) and storage/ (files, when stored locally). Back it
    up with PocketBase's backups (dashboard, or its backup API) or by
    copying the volume while the server is stopped.
  - Run one replica of each service: one process owns the SQLite database,
    and the sidecar keeps a document's editors in memory.

The binary is on the image's PATH. Run by name, it uses pb_data under the
working directory, so commands run in the container's default working
directory (/opt/outline) need no --dir; with another one, pass
--dir=/opt/outline/pb_data. A superuser opens the dashboard at /_/:

	docker compose exec outline outline-pocketbase superuser upsert EMAIL PASSWORD

The PocketBase workflow (.github/workflows/pocketbase.yml) checks the Go
server, the sidecar without a database and the image under docker compose.
The Publish PocketBase image workflow (pocketbase-publish.yml) publishes the
image for amd64 and arm64 to ghcr.io/milesibastos/outline on v* tags, in
place of the Node server's image, which only outline/outline publishes; set
OUTLINE_IMAGE to it to deploy without building.

# Upgrading PocketBase

PocketBase left GitHub after v0.40.6 (github.com/pocketbase/pocketbase is
archived). Its releases, changelog and discussions are now on its author's
own host, https://ganigeorgiev.com/pocketbase/pocketbase, and the Go module
is ganigeorgiev.com/pocketbase/pocketbase (with ganigeorgiev.com/pocketbase/dbx
and ganigeorgiev.com/pocketbase/ozzo-validation/v4). pocketbase.io shows the
current version in its header. The Go module proxy serves the releases, so
they can be checked from here even where the host itself cannot be reached:

	go list -m -u ganigeorgiev.com/pocketbase/pocketbase          # current and newer version
	go list -m -versions ganigeorgiev.com/pocketbase/pocketbase   # every release, oldest first
	go mod download -json ganigeorgiev.com/pocketbase/pocketbase@latest   # Dir holds CHANGELOG.md

To upgrade, read CHANGELOG.md from the current version up (breaking
changes are marked with a warning sign), then run
go get ganigeorgiev.com/pocketbase/pocketbase@VERSION and go mod tidy, fix
what no longer builds, run go vet and go test, and check the web app with
the verify-web skill. What the server relies on and a release may change:

  - The context of a write. reqctx values (actor, event options) ride on
    app.WithContext(ctx) since v0.43.0. Record hooks read them with
    e.App.Context(), and writes made through e.App inside a hook inherit
    them. OnRecordAfter*Success hooks get the app that began the
    transaction, which may not carry them: work that needs the actor after
    the commit is scheduled with events.AfterCommit from the inner hook.
    Cascaded deletes run with the app's own context (records.Register).
  - The Authorization header. Since v0.42.0 PocketBase refuses a token it
    cannot resolve to one of its auth records; api.AllowOutlineTokens
    removes that check, as Outline's API keys and OAuth tokens use the
    header (main.go, and testutil.Handler for tests).

# Moving from the Node server

A deploy of the Node server moves with its data in one cutover. Postgres is
only read, so going back is starting the Node server again:

 1. Bring the Node server to this repository's version, so that its
    Postgres has the migrations the collections were generated from (the
    import refuses another schema). Then stop it (web and worker), so that
    nothing changes during the copy, and back up Postgres (pg_dump) and its
    files.
 2. Write .env from the Node server's settings. Keep URL, SECRET_KEY (it
    decrypts the integration secrets the import copies) and the sign-in
    providers, add SIDECAR_SECRET, and set DATABASE_URL to the Node
    server's Postgres, reachable from a container: a Postgres on the Docker
    host is host.docker.internal, if it listens on the Docker bridge
    (listen_addresses) and pg_hba.conf lets the containers' addresses in.
    For S3 storage, also set FILE_STORAGE_PREFIX to empty, and after the
    import set the bucket in the dashboard before people sign in.
 3. Build this version's image with docker compose build (with
    OUTLINE_IMAGE, pull it with docker compose pull instead), as the import
    service reuses an image built or pulled before. Then copy the data into
    the outline-data volume with the import service, as shown below. For
    local storage, mount the Node server's files
    (FILE_STORAGE_LOCAL_ROOT_DIR, or its volume's directory on the host).
    It verifies the copy (see Importing from Postgres); after a failure,
    start again from an empty volume (docker compose down -v).
 4. Remove DATABASE_URL from .env, which every service reads, so that the
    Node server's Postgres password does not stay in the running
    containers. Start it with docker compose up -d, sign in and open a few
    documents and files. Redirect the domain once it works.
 5. To go back, stop this deploy and start the Node server: it still has
    every record from before the cutover, and changes made here since are
    not carried back. Retire Postgres and Redis once the cutover holds,
    keeping the backup.

The import, with local storage and then with S3:

	docker compose run --rm -v /srv/outline/data:/node-data:ro import --files-dir /node-data
	docker compose run --rm import

# Importing from Postgres

	go run . import-postgres --dsn postgres://user@localhost/outline \
	  --files-dir /var/lib/outline/data

copies an Outline Postgres database, migrated to the version the
collections were generated from, into an empty PocketBase database: every
table, accounts and provider identities for sign-in, documents' Y.js state,
attachment records and, with --files-dir, the files of local storage. It
rebuilds the search indexes and then verifies the copy against Postgres
(row counts, values per column, binary values, relations, search and
accounts). internal/pgimport's package doc has the details.

# File storage

internal/files ports server/storage/files and the attachment routes. Files
live in PocketBase's filesystem under their Outline storage key
(uploads/<userId>/<attachmentId>/<name>), so PocketBase's storage settings
decide between the local disk (pb_data/storage) and S3. The package doc has
the details and the environment variables.

# Collaboration

Y.js collaboration (Hocuspocus) and ProseMirror conversions stay in Node, in
a sidecar without Postgres or Redis (server/sidecar, see its index.ts).
internal/collab connects the two, authenticated with SIDECAR_SECRET:

  - /collaboration/<room> is proxied to the sidecar at SIDECAR_URL
    (default http://127.0.0.1:3002), WebSocket upgrades included, so the web
    app connects to Outline's origin as before.
  - The sidecar calls POST /internal/collaboration.authenticate, .load,
    .initialize, .store, .view, .sessions and .scope. authenticate verifies the session or
    collaboration token and applies policy.CanReadDocument and
    CanUpdateDocument; store is documentCollaborativeUpdater, including the
    documents.update event, and also saves the Markdown text so the FTS5
    index follows collaborative edits.
  - The sidecar reports the documents with authenticated connections to
    .sessions (collaborationSessionExists), and asks .scope for the members
    of a group and the documents in a collection when it closes connections
    after an access change. DocumentStateProcessor and
    FlattenDocumentStateTask replace large state that is mostly edit
    history once the document is idle and nobody has it open.
  - internal/content calls the sidecar's conversion routes. The sidecar runs
    imports on a worker thread, so that they do not hold up collaboration.
*/
package main
