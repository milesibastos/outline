package documents

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/list"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/links"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/records"
)

const (
	// documentVersion is DOCUMENT_VERSION, the version of new documents.
	documentVersion = 2
	// maxTitleLength and maxTextLength are DocumentValidation's.
	maxTitleLength = 100
	maxTextLength  = 1500 * 1024
	// PersonalCollectionID is PersonalCollectionId, the collectionId that
	// names the actor's personal collection.
	PersonalCollectionID = "personal"
)

// headingPrefixes are the HeadingPrefixStyle values.
var headingPrefixes = []string{"none", "numeric", "alphanumeric", "outline"}

// fields are the attributes documents.create and documents.update share.
// Pointers are nil when the key was not sent (or, for text, title and
// fullWidth, sent as null); icon and color sent as null are "".
type fields struct {
	title, text, icon, color *string
	fullWidth                *bool
	preferences              map[string]any
	ownerIDs                 []string
	ownersSet                bool
	editorVersion            string
}

func readFields(r *service.Request, b api.Body) (f fields, err error) {
	if v, ok, err := api.Get[string](b, "title"); err != nil {
		return f, err
	} else if ok {
		f.title = &v
	}
	if v, ok, err := api.Get[string](b, "text"); err != nil {
		return f, err
	} else if ok {
		if utf8.RuneCountInString(v) > maxTextLength {
			return f, api.ValidationError("text: Too big: expected string to have <=%d characters", maxTextLength)
		}
		f.text = &v
	}
	icon, err := b.Icon("icon")
	if err != nil {
		return f, err
	}
	color, err := collections.ReadColor(b)
	if err != nil {
		return f, err
	}
	if b.Has("icon") {
		f.icon = &icon
	}
	if b.Has("color") {
		f.color = &color
	}
	if v, ok, err := api.Get[bool](b, "fullWidth"); err != nil {
		return f, err
	} else if ok {
		f.fullWidth = &v
	}
	prefs, ok, err := api.Get[struct {
		HeadingPrefix *string `json:"headingPrefix"`
	}](b, "preferences")
	if err != nil {
		return f, err
	}
	if ok {
		f.preferences = map[string]any{}
		if p := prefs.HeadingPrefix; p != nil {
			if !slices.Contains(headingPrefixes, *p) {
				return f, api.ValidationError("preferences.headingPrefix: Invalid option")
			}
			f.preferences["headingPrefix"] = *p
		}
	}
	f.editorVersion = r.E.Request.Header.Get("x-editor-version")
	f.ownerIDs, f.ownersSet, err = collections.ReadOwnerIDs(b)
	return f, err
}

// apply sets the sent fields on the document. preferences are merged
// into the document's.
func (f fields) apply(d *core.Record) {
	for key, v := range map[string]*string{"title": f.title, "icon": f.icon, "color": f.color} {
		if v != nil {
			d.Set(key, *v)
		}
	}
	if f.fullWidth != nil {
		d.Set("fullWidth", *f.fullWidth)
	}
	if f.preferences != nil {
		prefs := map[string]any{}
		_ = d.UnmarshalJSONField("preferences", &prefs)
		maps.Copy(prefs, f.preferences)
		d.Set("preferences", prefs)
	}
}

// applyText runs a text update in the sidecar for the actor. The sidecar
// rejecting the update, such as a patch whose findText is not in the
// document, is a validation error.
func (h *handlers) applyText(r *service.Request, u content.Update) (*content.Updated, error) {
	u.ActorID = r.Actor.ID()
	out, err := h.deps.Content.ApplyUpdate(r.Ctx, u)
	var se *content.Error
	if errors.As(err, &se) && se.Status == http.StatusBadRequest {
		return nil, api.ValidationError("%s", se.Message)
	}
	return out, err
}

// respondDocument responds with the document as committed.
func respondDocument(r *service.Request, id string, withDeleted bool) error {
	d, err := Load(r, r.E.App, id, "read", withDeleted)
	if err != nil {
		return err
	}
	data, err := r.Present.Document(r.Ctx, d, present.DocumentOptions{})
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{"data": data, "policies": policy.DocumentPolicies(r.Actor, []*policy.Document{d})})
}

// --- documents.create ------------------------------------------------------

func (h *handlers) create(r *service.Request, b api.Body) error {
	f, err := readFields(r, b)
	if err != nil {
		return err
	}
	id, err := b.OptionalUUID("id")
	if err != nil {
		return err
	}
	publishNow, err := b.Bool("publish", false)
	if err != nil {
		return err
	}
	collectionID, err := readCollectionID(b)
	if err != nil {
		return err
	}
	parentID, err := b.OptionalUUID("parentDocumentId")
	if err != nil {
		return err
	}
	templateID, err := b.OptionalUUID("templateId")
	if err != nil {
		return err
	}
	index := 0
	if v, ok, err := api.Get[float64](b, "index"); err != nil {
		return err
	} else if ok {
		index = int(v)
	}
	createdAt, err := readCreatedAt(b)
	if err != nil {
		return err
	}
	if publishNow && parentID == "" && collectionID == "" {
		return api.ValidationError("collectionId or parentDocumentId is required to publish")
	}

	collectionID, err = authorizeCreate(r, collectionID, parentID)
	if err != nil {
		return err
	}

	// The template is authorized before the text is converted, as the
	// route does before calling documentCreator.
	var template *core.Record
	if templateID != "" {
		if template, err = readTemplate(r, r.E.App, templateID); err != nil {
			return err
		}
	}

	// The copies of the text's images are deleted unless the document is
	// saved, as Node's are rolled back with its transaction.
	discard, saved := func() {}, false
	defer func() {
		if !saved {
			discard()
		}
	}()

	ctx := r.E.Request.Context()
	meta, _ := ctx.Value(sourceMetadataKey{}).(map[string]any)
	var applied *content.Updated
	var state string
	if file, ok := ctx.Value(importKey{}).(content.ImportFile); ok {
		im, err := h.convertImport(r, file)
		if err != nil {
			return importError(r, err)
		}
		applied, state, meta, template = im.applied, im.state, im.metadata, nil
		discard = func() { im.discard(r) }
		im.fill(&f)
	} else {
		if f.text != nil && *f.text != "" {
			text := *f.text

			// The route's preprocessing, which documentCreator does not do.
			if !TextAsSent(ctx) {
				text = links.ConvertBareEmbedURLs(text)
				if text, discard, err = h.deps.ReplaceMarkdownImages(r, text, false); err != nil {
					return err
				}
			}
			u := content.Update{Content: content.EmptyDoc, Markdown: text, EditMode: content.EditReplace}
			if applied, err = h.applyText(r, u); err != nil {
				return err
			}
		}
		if template != nil {
			// Sent text wins over the template's content, and a sent title
			// over its title. The content is only sent when it is used.
			if applied == nil || f.title == nil {
				t, err := h.applyTemplate(r, template, applied == nil)
				if err != nil {
					return err
				}
				if applied == nil {
					applied = &t.Updated
				}
				if f.title == nil {
					f.title = &t.Title
				}
			}
			f.fromTemplate(b, template)
		}
	}

	var ownerIDs []string
	if len(f.ownerIDs) > 0 {
		if ownerIDs, err = collections.ValidateOwners(r.E.App, r.Actor, f.ownerIDs, nil); err != nil {
			return err
		}
	}

	var docID string
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		d, err := newDocument(tx, r, f, applied)
		if err != nil {
			return err
		}
		if meta != nil {
			d.Set("sourceMetadata", meta)
		}
		if state != "" {
			d.Set("state", state)
		}
		if id != "" {
			d.Id = id
		}
		if collectionID, err = personalCollection(r, tx, collectionID); err != nil {
			return err
		}
		d.Load(map[string]any{"outlineCollectionId": collectionID, "parentDocumentId": parentID})
		if template != nil {
			d.Set("templateId", template.Id)
		}
		docID = d.Id
		if d, err = insert(r, tx, d, publishNow, &index); err != nil {
			return err
		}
		// Owners are assigned after authorizing, as ownership grants
		// permissions.
		if len(ownerIDs) > 0 {
			p, err := policy.LoadDocument(tx, r.Actor, d)
			if err != nil {
				return err
			}
			if !policy.CanDocument(r.Actor, "manageOwners", p) {
				return api.AuthorizationError()
			}
			d.Set("ownerIds", ownerIDs)
			if err := tx.SaveWithContext(r.Ctx, d); err != nil {
				return err
			}
		}
		if err := grantOwnerAccess(r, tx, d, ownerIDs); err != nil {
			return err
		}
		// The saves are silent with createdAt: it is the time of both.
		if createdAt.IsZero() {
			return nil
		}
		at, err := types.ParseDateTime(createdAt)
		if err != nil {
			return err
		}
		_, err = tx.DB().Update(documentsName, dbx.Params{"createdAt": at.String(), "updatedAt": at.String()}, dbx.HashExp{"id": d.Id}).Execute()
		return err
	})
	if err != nil {
		return err
	}
	saved = true
	return respondDocument(r, docID, false)
}

// applyTemplate fills in the template's variables for the actor in the
// sidecar, as documentCreator does with replaceTemplateVariables. With
// withContent, the template is sent in the one form the sidecar reads:
// content, else state, else text. Without it only the title is filled in,
// and the sidecar does not read the template's content, as documentCreator
// does not when text is sent.
func (h *handlers) applyTemplate(r *service.Request, t *core.Record, withContent bool) (*content.AppliedTemplate, error) {
	var source content.DocumentSource
	if withContent {
		if source.Content = storedContent(t); source.Content == nil {
			if source.State = t.GetString("state"); source.State == "" {
				source.Text = t.GetString("text")
			}
		}
	}
	return h.deps.Content.ApplyTemplate(r.Ctx, content.TemplateApplication{
		Template: source,
		Title:    t.GetString("title"),
		User:     content.TemplateUser{Name: r.Actor.User.GetString("name"), Language: r.Actor.User.GetString("language")},
	})
}

// fromTemplate takes the icon, color and fullWidth that the request does
// not set, or sets to null, from the template, as documentCreator does
// (icon ?? template.icon).
func (f *fields) fromTemplate(b api.Body, t *core.Record) {
	if !b.Set("icon") {
		icon := t.GetString("icon")
		f.icon = &icon
	}
	if !b.Set("color") {
		color := t.GetString("color")
		f.color = &color
	}
	if f.fullWidth == nil {
		fullWidth := t.GetBool("fullWidth")
		f.fullWidth = &fullWidth
	}
}

// personalCollection resolves the PersonalCollectionID that authorizeCreate
// returned, creating the actor's personal collection in tx, as
// documentCreator does with personalCollectionLoader. Other ids are
// returned unchanged.
func personalCollection(r *service.Request, tx core.App, collectionID string) (string, error) {
	if collectionID != PersonalCollectionID {
		return collectionID, nil
	}
	c, err := collections.LoadPersonal(r, tx)
	if err != nil {
		return "", err
	}
	return c.Id, authorizeCollection(r, tx, c, "createDocument")
}

// insert saves the new document d as documentCreator does, with a
// documents.create event, then publishes it to its collection at index
// when publishNow, with a documents.publish event unless it has no title.
// It returns the saved document.
func insert(r *service.Request, tx core.App, d *core.Record, publishNow bool, index *int) (*core.Record, error) {
	d, err := insertDraft(r, tx, d)
	if err != nil || !publishNow {
		return d, err
	}
	c, err := publishTarget(tx, d)
	if err != nil {
		return nil, err
	}
	if err := publish(r, tx, d, c, index); err != nil {
		return nil, err
	}
	return d, savePublished(r, tx, d)
}

// insertDraft saves the new document d with its create event, and returns
// it read again.
func insertDraft(r *service.Request, tx core.App, d *core.Record) (*core.Record, error) {
	if err := tx.SaveWithContext(r.Audited(reqctx.EventOptions{Name: "create"}), d); err != nil {
		return nil, err
	}

	// A saved record keeps the blank original of a new one, so reload it:
	// the next save then compares to the stored draft, as Sequelize does
	// after a save, and its event and hooks see only what changed.
	return tx.FindRecordById(documentsName, d.Id)
}

// publishTarget is the collection that the new document d is published
// into.
func publishTarget(tx core.App, d *core.Record) (*core.Record, error) {
	collectionID := d.GetString("outlineCollectionId")
	if collectionID == "" {
		return nil, api.InvalidRequestError("collectionId is required to publish")
	}
	c, err := records.FindByPk(tx, "collections", collectionID, false)
	if err != nil {
		return nil, err
	}
	// The collection was authorized before the transaction, and may have
	// been deleted since.
	if c == nil {
		return nil, api.AuthorizationError()
	}
	return c, nil
}

// savePublished saves the document that insert published, with the
// publish event when it has a title.
func savePublished(r *service.Request, tx core.App, d *core.Record) error {
	ctx := r.Ctx
	if d.GetString("title") != "" {
		ctx = r.Audited(reqctx.EventOptions{Name: "publish"})
	}
	return tx.SaveWithContext(ctx, d)
}

// readCreatedAt reads createdAt, which must be in the past.
func readCreatedAt(b api.Body) (time.Time, error) {
	t, err := readDate(b, "createdAt", time.Time{})
	if err == nil && !t.IsZero() && !t.Before(time.Now()) {
		err = api.ValidationError("createdAt: createdAt must be in the past")
	}
	return t, err
}

type sourceMetadataKey struct{}

// WithSourceMetadata returns ctx with the sourceMetadata of the document
// that documents.create makes, such as the file its content came from.
// The API's body does not take it, so only callers inside the server (the
// MCP create_document tool) set it.
func WithSourceMetadata(ctx context.Context, meta map[string]any) context.Context {
	return context.WithValue(ctx, sourceMetadataKey{}, meta)
}

type textAsSentKey struct{}

// WithTextAsSent returns ctx for a documents.create that takes its text as
// sent, as documentCreator does: the text preprocessing that only the Node
// route does (convertBareUrlsToEmbedMarkdown and replaceImagesWithAttachments)
// is skipped. The MCP create_document tool sets it, as the Node tool calls
// documentCreator directly, and so do the onboarding guides, which Node
// saves with Document.createWithCtx. The MCP comment tools set it for
// comments.create and comments.update, whose images the Node tools do not
// copy either.
func WithTextAsSent(ctx context.Context) context.Context {
	return context.WithValue(ctx, textAsSentKey{}, true)
}

// TextAsSent reports whether ctx was returned by WithTextAsSent.
func TextAsSent(ctx context.Context) bool {
	asSent, _ := ctx.Value(textAsSentKey{}).(bool)
	return asSent
}

// newDocument builds a draft of the actor with the request's fields and
// the text the sidecar converted (documentCreator).
func newDocument(tx core.App, r *service.Request, f fields, applied *content.Updated) (*core.Record, error) {
	d, err := records.NewIn(tx, documentsName)
	if err != nil {
		return nil, err
	}
	d.Load(map[string]any{
		"teamId":           r.Actor.TeamID(),
		"createdById":      r.Actor.ID(),
		"lastModifiedById": r.Actor.ID(),
		"editorVersion":    f.editorVersion,
	})
	f.apply(d)
	if applied != nil {
		d.Set("content", applied.Content)
		d.Set("text", applied.Text)
	}
	return d, nil
}

// authorizeCreate is authorizeDocumentCreate: a child document needs
// createChildDocument on its parent, a document in a collection
// createDocument on it, and a draft without a collection createDocument
// on the workspace. It returns the id of the document's collection, or
// PersonalCollectionID for a personal collection to create
// (personalCollection).
func authorizeCreate(r *service.Request, collectionID, parentID string) (string, error) {
	app := r.E.App
	switch {
	case parentID != "":
		parent, err := Load(r, app, parentID, "createChildDocument", false)
		if err != nil {
			return "", err
		}
		return parent.GetString("outlineCollectionId"), nil
	case collectionID == PersonalCollectionID:
		// A personal collection that does not exist yet is created in the
		// document's transaction (personalCollection), so a failed create
		// leaves none behind.
		c, err := collections.FindPersonal(app, r.Actor)
		if err != nil {
			return "", err
		}
		if c == nil {
			if !policy.CanCreatePersonalCollection(r.Actor) {
				return "", api.AuthorizationError()
			}
			return PersonalCollectionID, nil
		}
		return c.Id, authorizeCollection(r, app, c, "createDocument")
	case collectionID != "":
		c, err := collections.Load(r, app, collectionID, "createDocument", false)
		if err != nil {
			return "", err
		}
		return c.Id, nil
	}
	if !policy.CanCreateDocument(r.Actor) {
		return "", api.AuthorizationError()
	}
	return "", nil
}

// --- documents.update ------------------------------------------------------

// update is a documents.update request.
type update struct {
	fields
	id string
	// reason is deprecatedReason, set when sent (null as ""), and
	// reasonOnly when it is all the request changes.
	reason                string
	reasonSet, reasonOnly bool
	insights              *bool
	publish               bool
	collectionID          string
	templateID            string
	lastRevision          *int
	mode                  content.EditMode
	findText              string
}

// updateFields are the fields of DocumentsUpdateSchema other than id and
// deprecatedReason.
var updateFields = []string{
	"title", "text", "icon", "color", "fullWidth", "preferences", "insightsEnabled",
	"publish", "templateId", "collectionId", "lastRevision", "append", "editMode",
	"findText", "apiVersion", "ownerIds",
}

func readUpdate(r *service.Request, b api.Body) (u update, err error) {
	if u.fields, err = readFields(r, b); err != nil {
		return u, err
	}
	if u.id, err = b.ID("id"); err != nil {
		return u, err
	}
	if u.reason, u.reasonSet, err = readReason(b, "deprecatedReason"); err != nil {
		return u, err
	}

	// Like zod, which drops keys the schema does not know before the Node
	// handler counts them, unknown keys leave a reason-only update one.
	u.reasonOnly = u.reasonSet && !slices.ContainsFunc(updateFields, b.Has)
	if v, ok, err := api.Get[bool](b, "insightsEnabled"); err != nil {
		return u, err
	} else if ok {
		u.insights = &v
	}
	if u.publish, err = b.Bool("publish", false); err != nil {
		return u, err
	}
	if u.collectionID, err = b.OptionalUUID("collectionId"); err != nil {
		return u, err
	}
	if u.templateID, err = b.OptionalUUID("templateId"); err != nil {
		return u, err
	}
	if u.lastRevision, err = readNonNegativeInt(b, "lastRevision"); err != nil {
		return u, err
	}
	modes := []string{string(content.EditReplace), string(content.EditAppend), string(content.EditPrepend), string(content.EditPatch)}
	mode, _, err := b.OneOf("editMode", modes...)
	if err != nil {
		return u, err
	}
	u.mode = content.EditMode(mode)
	appendText, err := b.Bool("append", false)
	if err != nil {
		return u, err
	}
	if u.findText, err = b.String("findText"); err != nil {
		return u, err
	}
	noText := u.text == nil || *u.text == ""
	switch {
	case noText && (appendText || u.mode == content.EditAppend || u.mode == content.EditPrepend):
		return u, api.ValidationError("text is required when using append, prepend, or editMode")
	case u.mode == content.EditPatch && u.text == nil:
		return u, api.ValidationError("text is required when using patch editMode")
	case u.mode == content.EditPatch && u.findText == "":
		return u, api.ValidationError("findText is required when using patch editMode")
	}
	if u.mode == "" {
		u.mode = content.EditReplace
		if appendText {
			u.mode = content.EditAppend
		}
	}
	return u, nil
}

func (h *handlers) update(r *service.Request, b api.Body) error {
	u, err := readUpdate(r, b)
	if err != nil {
		return err
	}

	// The copies of the text's images are deleted unless the update is
	// saved, as Node's are rolled back with its transaction.
	discard, saved := func() {}, false
	defer func() {
		if !saved {
			discard()
		}
	}()
	text := u.text
	if text != nil {
		// The whole request is authorized before the images of the text
		// are copied, as the route does before documentUpdater. The
		// transaction authorizes it again. documentUpdater copies only the
		// base64 images of the text.
		if _, _, err := authorizeUpdate(r, r.E.App, u); err != nil {
			return err
		}
		var copied string
		if copied, discard, err = h.deps.ReplaceMarkdownImages(r, *text, true); err != nil {
			return err
		}
		text = &copied
	}

	// The sidecar applies the text before the transaction, so SQLite's
	// write lock is not held while it runs. When the document changed
	// meanwhile, such as the collaboration server creating its first
	// state, the text is applied again over the new state, as Node waits
	// for the row lock. Like Node, a later state generation is refused.
	var docID string
	err = retryWhileChanged("Document was modified during the update", func() (err error) {
		docID, err = h.tryUpdate(r, u, text)
		return err
	})
	if err != nil {
		return err
	}
	saved = true
	return respondDocument(r, docID, u.reasonOnly)
}

// tryUpdate runs documents.update once, with text, the request's text with
// its images copied, and returns the document's id. It returns
// errDocumentChanged when the document changed after the text was applied.
func (h *handlers) tryUpdate(r *service.Request, u update, text *string) (string, error) {
	var (
		base    *core.Record
		applied *content.Updated
	)
	if text != nil {
		// Read after the images were copied, which can be slow, so that a
		// change saved meanwhile is not refused as a conflict.
		d, err := Load(r, r.E.App, u.id, "update", false)
		if err != nil {
			return "", err
		}
		base = d.Record
		req := content.Update{Markdown: *text, EditMode: u.mode, FindText: u.findText}
		switch {
		case d.GetString("state") != "":
			req.State = d.GetString("state")
		case !records.IsNull(d.Record, "content"):
			req.Content = content.Data(d.GetString("content"))
		default:
			req.Text = d.GetString("text")
		}
		if applied, err = h.applyText(r, req); err != nil {
			return "", err
		}
	}

	var docID string
	err := r.E.App.RunInTransaction(func(tx core.App) error {
		d, target, err := authorizeUpdate(r, tx, u)
		if err != nil {
			return err
		}
		docID = d.Id
		if u.lastRevision != nil && d.GetInt("revisionCount") != *u.lastRevision {
			return api.DocumentConflictError("")
		}
		if base != nil && changedSince(base, d.Record) {
			if d.GetInt("stateGeneration") != base.GetInt("stateGeneration") {
				return api.DocumentConflictError("Document was modified during the update")
			}
			return errDocumentChanged
		}
		if u.reasonSet {
			return updateReason(r, tx, d, u.reason)
		}
		return updateDocument(r, tx, d.Record, target, u, applied)
	})
	return docID, err
}

// changedSince reports whether d changed after base was read, which
// Outline rules out by saving under a row lock. Every save stamps
// updatedAt, except silent ones: the collaboration server's first state
// changes only the state, and anchoring an inline comment only the content.
// Every save with hooks and every collaborative save also counts a
// revision, which tells apart two saves in the same millisecond.
func changedSince(base, d *core.Record) bool {
	return d.GetString("updatedAt") != base.GetString("updatedAt") ||
		d.GetInt("revisionCount") != base.GetInt("revisionCount") ||
		d.GetInt("stateGeneration") != base.GetInt("stateGeneration") ||
		d.GetString("state") != base.GetString("state") ||
		d.GetString("content") != base.GetString("content")
}

// authorizeUpdate loads the document and authorizes each change of the
// request. It returns the collection to publish to when publishing.
func authorizeUpdate(r *service.Request, app core.App, u update) (*policy.Document, *core.Record, error) {
	action := "update"
	if u.reasonOnly {
		action = "updateDeprecatedReason"
	}
	d, err := Load(r, app, u.id, action, u.reasonOnly)
	if err != nil {
		return nil, nil, err
	}
	for _, check := range []struct {
		when   bool
		action string
	}{
		{u.reasonSet && !u.reasonOnly, "updateDeprecatedReason"},
		{d.Collection != nil && u.insights != nil, "updateInsights"},
		{u.ownersSet, "manageOwners"},
	} {
		if check.when && !policy.CanDocument(r.Actor, check.action, d) {
			return nil, nil, api.AuthorizationError()
		}
	}
	var target *core.Record
	if u.publish {
		if target, err = authorizePublish(r, app, d, u.collectionID); err != nil {
			return nil, nil, err
		}
	}
	if u.templateID != "" && u.templateID != d.GetString("templateId") {
		if _, err := readTemplate(r, app, u.templateID); err != nil {
			return nil, nil, err
		}
	}
	return d, target, nil
}

// authorizePublish is authorizeDocumentPublish: publishing places the
// document in its collection, or collectionID for a draft without one,
// which needs createDocument there, or createChildDocument on its parent
// when the parent is in that collection. It returns the collection.
func authorizePublish(r *service.Request, app core.App, d *policy.Document, collectionID string) (*core.Record, error) {
	if d.IsDraft() && !policy.CanDocument(r.Actor, "publish", d) {
		return nil, api.AuthorizationError()
	}
	c := d.Collection
	if d.GetString("outlineCollectionId") == "" {
		if collectionID == "" {
			return nil, api.ValidationError("collectionId is required to publish a draft without collection")
		}
		rec, err := collections.Find(app, collectionID, false)
		if err != nil {
			return nil, err
		}
		c = nil
		if rec != nil {
			if c, err = policy.LoadCollection(app, r.Actor, rec); err != nil {
				return nil, err
			}
		}
	}
	if c == nil {
		return nil, api.AuthorizationError()
	}
	if parentID := d.GetString("parentDocumentId"); parentID != "" {
		parent, err := Find(app, parentID, false)
		if err != nil {
			return nil, err
		}
		if parent != nil && parent.GetString("outlineCollectionId") == c.Id {
			p, err := policy.LoadDocument(app, r.Actor, parent)
			if err != nil {
				return nil, err
			}
			if !policy.CanDocument(r.Actor, "createChildDocument", p) {
				return nil, api.AuthorizationError()
			}
			return c.Record, nil
		}
	}
	if !policy.CanCollection(r.Actor, "createDocument", c) {
		return nil, api.AuthorizationError()
	}
	return c.Record, nil
}

// updateReason changes the deprecation reason of an archived or deleted
// document. Outline saves it silently, so the archive notice keeps showing
// when the document was archived (its updatedAt); PocketBase's autodate
// field has no such switch, so updatedAt is written back after the save.
func updateReason(r *service.Request, tx core.App, d *policy.Document, reason string) error {
	if d.IsActive() {
		return api.ValidationError("The document must be archived or deleted")
	}
	if reason == d.GetString("deprecatedReason") {
		return nil
	}
	updatedAt := d.GetString("updatedAt")
	d.Set("deprecatedReason", reason)
	if err := tx.SaveWithContext(r.Audited(reqctx.EventOptions{}), d.Record); err != nil {
		return err
	}
	_, err := tx.DB().Update(documentsName, dbx.Params{"updatedAt": updatedAt}, dbx.HashExp{"id": d.Id}).Execute()
	return err
}

// updateDocument is documentUpdater without the deprecation reason: the
// request's fields and text are applied, then the document is published
// to target, or saved when it changed, and new owners get access.
func updateDocument(r *service.Request, tx core.App, d, target *core.Record, u update, applied *content.Updated) error {
	before := d.GetStringSlice("ownerIds")
	if u.ownersSet {
		ids, err := collections.ValidateOwners(tx, r.Actor, u.ownerIDs, before)
		if err != nil {
			return err
		}
		if !collections.SameSet(before, ids) {
			d.Set("ownerIds", ids)
		}
	}
	if u.title != nil {
		title := strings.TrimSpace(*u.title)
		u.title = &title
	}
	u.fields.apply(d)
	if u.editorVersion != "" {
		d.Set("editorVersion", u.editorVersion)
	}
	if u.templateID != "" {
		d.Set("templateId", u.templateID)
	}
	if u.insights != nil {
		d.Set("insightsEnabled", *u.insights)
	}
	if applied != nil {
		d.Set("content", applied.Content)
		d.Set("text", applied.Text)
		if applied.State != "" {
			d.Set("state", applied.State)
		}
	}

	switch {
	case u.publish && target != nil:
		// Publishing a published document is a save with the event.
		if d.GetString("publishedAt") == "" {
			zero := 0
			if err := publish(r, tx, d, target, &zero); err != nil {
				return err
			}
		}
		touch(r, d)
		if err := tx.SaveWithContext(r.Audited(reqctx.EventOptions{Name: "publish"}), d); err != nil {
			return err
		}
	case applied != nil || records.Changed(d):
		touch(r, d)
		if err := tx.SaveWithContext(r.Audited(reqctx.EventOptions{}), d); err != nil {
			return err
		}
	}
	if added := list.SubtractSlice(d.GetStringSlice("ownerIds"), before); len(added) > 0 {
		return grantOwnerAccess(r, tx, d, added)
	}
	return nil
}
