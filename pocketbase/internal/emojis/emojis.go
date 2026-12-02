// Package emojis ports Outline's emojis.* API endpoints
// (server/routes/api/emojis) and the Emoji model's hooks: a workspace's
// custom emojis, each an image attachment with a shortcode name.
//
// emojis.redirect serves the image as attachments.redirect does, to the
// workspace or to the readers of a public share of the same workspace.
package emojis

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/shares"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
	"github.com/milesibastos/outline/pocketbase/records"
)

// Audited are the collections the emojis.* endpoints audit (emojis.create
// and emojis.delete).
var Audited = []string{"emojis"}

// Register binds the emojis.* endpoints. fc signs the image downloads of
// emojis.redirect. The app must audit Audited (events.Register).
func Register(app core.App, deps service.Deps, fc files.Config) {
	bindHooks(app)
	routes := []service.Route{
		{Name: "emojis.info", Fn: info},
		{Name: "emojis.list", Fn: list},
		{Name: "emojis.create", Fn: create, Limit: &service.Limit{Requests: 25, Window: time.Minute}},
		{Name: "emojis.update", Fn: update},
		{Name: "emojis.delete", Fn: remove},
	}
	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		service.Bind(se.Router, deps, routes)
		se.Router.GET("/api/emojis.redirect", redirect(deps.Auth, fc)).
			Bind(api.Envelope(), auth.OptionalUser(deps.Auth))
		return se.Next()
	})
}

const (
	collection = "emojis"

	// maxNameLength is EmojiValidation.maxNameLength.
	maxNameLength = 25

	// maxFileSize is AttachmentValidation.emojiMaxFileSize (1 MB).
	maxFileSize = 1_000_000

	// maxFileSizeText is bytesToHumanReadable(maxFileSize) on the server,
	// which counts in binary units.
	maxFileSizeText = "976.56 KB"
)

// contentTypes is AttachmentValidation.emojiContentTypes.
var contentTypes = []string{"image/png", "image/webp", "image/gif", "image/jpeg", "image/jpg"}

// related loads the attachments and creators of emojis, deleted ones
// included (paranoid: false).
func related(app core.App, emojis []*core.Record) (attachments, users map[string]*core.Record, err error) {
	var attachmentIDs, userIDs []string
	for _, e := range emojis {
		attachmentIDs = append(attachmentIDs, e.GetString("attachmentId"))
		userIDs = append(userIDs, e.GetString("createdById"))
	}
	if attachments, err = present.ByID(app, "attachments", attachmentIDs); err != nil {
		return nil, nil, err
	}
	users, err = present.ByID(app, "users", userIDs)
	return attachments, users, err
}

// respond answers with one emoji and its policy.
func respond(r *service.Request, emoji, attachment, createdBy *core.Record) error {
	return api.OK(r.E, map[string]any{
		"data":     present.Emoji(emoji, attachmentURL(attachment), createdBy),
		"policies": policy.EmojiPolicies(r.Actor, []*core.Record{emoji}),
	})
}

// attachmentURL is Attachment.url: the redirect for a private attachment,
// which signs a download for the session, and the file's own URL for a
// public one. A missing attachment has no URL. It lives here because
// internal/present cannot import internal/files, which depends on it.
func attachmentURL(a *core.Record) string {
	if a == nil {
		return ""
	}
	switch a.GetString("acl") {
	case "public-read", "public-read-write":
		return files.URLForKey(a.GetString("key"))
	}
	return "/api/attachments.redirect?id=" + a.Id
}

// findEmoji is Emoji.findOne({ rejectOnEmpty: true }).
func findEmoji(app core.App, where dbx.HashExp) (*core.Record, error) {
	emoji := &core.Record{}
	err := app.RecordQuery(collection).AndWhere(where).Limit(1).One(emoji)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, api.NotFoundError()
	}
	return emoji, err
}

// authorized is findEmoji followed by authorize(user, action, emoji).
func authorized(r *service.Request, app core.App, where dbx.HashExp, action string) (*core.Record, error) {
	emoji, err := findEmoji(app, where)
	if err != nil {
		return nil, err
	}
	if !policy.CanEmoji(r.Actor, action, emoji) {
		return nil, api.AuthorizationError()
	}
	return emoji, nil
}

func info(r *service.Request, b api.Body) error {
	id, err := b.OptionalUUID("id")
	if err != nil {
		return err
	}
	name, err := readName(b, false)
	if err != nil {
		return err
	}
	var where dbx.HashExp
	switch {
	case id != "":
		where = dbx.HashExp{"id": id}
	case name != "":
		where = dbx.HashExp{"name": name, "teamId": r.Actor.TeamID()}
	default:
		return api.ValidationError("body: Either id or name is required")
	}
	emoji, err := authorized(r, r.E.App, where, "read")
	if err != nil {
		return err
	}
	attachments, users, err := related(r.E.App, []*core.Record{emoji})
	if err != nil {
		return err
	}
	return respond(r, emoji, attachments[emoji.GetString("attachmentId")], users[emoji.GetString("createdById")])
}

func list(r *service.Request, b api.Body) error {
	query, err := b.String("query")
	if err != nil {
		return err
	}
	p, err := api.Paginate(r.E, b)
	if err != nil {
		return err
	}
	where := dbx.And(dbx.HashExp{"teamId": r.Actor.TeamID()})
	if query != "" {
		where = dbx.And(where, api.LikeContains("name", query))
	}
	var emojis []*core.Record
	err = r.E.App.RecordQuery(collection).AndWhere(where).
		OrderBy("createdAt DESC").
		Offset(int64(p.Offset)).Limit(int64(p.Limit)).
		All(&emojis)
	if err != nil {
		return err
	}
	total, err := r.E.App.CountRecords(collection, where)
	if err != nil {
		return err
	}
	attachments, users, err := related(r.E.App, emojis)
	if err != nil {
		return err
	}
	data := make([]map[string]any, len(emojis))
	for i, e := range emojis {
		data[i] = present.Emoji(e, attachmentURL(attachments[e.GetString("attachmentId")]), users[e.GetString("createdById")])
	}
	return api.OK(r.E, map[string]any{
		"pagination": p.Page(int(total)),
		"data":       data,
		"policies":   policy.EmojiPolicies(r.Actor, emojis),
	})
}

// readName reads an emoji name of 1 to 25 characters.
func readName(b api.Body, required bool) (string, error) {
	if !required && !b.Set("name") {
		return "", nil
	}
	name, err := b.Required("name")
	switch {
	case err != nil:
		return "", err
	case name == "":
		return "", api.ValidationError("name: Too small: expected string to have >=1 characters")
	case len([]rune(name)) > maxNameLength:
		return "", api.ValidationError("name: Too big: expected string to have <=%d characters", maxNameLength)
	}
	return name, nil
}

// usableAttachment finds an attachment the actor can read and checks that
// it can be a custom emoji (assertEmojiAttachment): a standalone image of
// at most 1 MB.
func usableAttachment(r *service.Request, app core.App, id string) (*core.Record, error) {
	attachment, err := app.FindRecordById("attachments", id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, api.NotFoundError()
	}
	if err != nil {
		return nil, err
	}
	if !policy.CanReadAttachment(r.Actor, attachment) {
		return nil, api.AuthorizationError()
	}
	switch {
	case attachment.GetString("documentId") != "":
		return nil, api.ValidationError("Attachment cannot be used as an emoji")
	case !slices.Contains(contentTypes, attachment.GetString("contentType")):
		return nil, api.ValidationError("Emoji must be a PNG, WebP, GIF, or JPEG image")
	case attachment.GetInt("size") > maxFileSize:
		return nil, api.ValidationError("Emoji is too large – the maximum size is %s", maxFileSizeText)
	}
	return attachment, nil
}

func create(r *service.Request, b api.Body) error {
	name, err := readName(b, true)
	if err != nil {
		return err
	}
	attachmentID, err := b.UUID("attachmentId")
	if err != nil {
		return err
	}
	if !policy.CanCreateEmoji(r.Actor) {
		return api.AuthorizationError()
	}

	attachment, err := usableAttachment(r, r.E.App, attachmentID)
	if err != nil {
		return err
	}
	emoji, err := records.NewIn(r.E.App, collection)
	if err != nil {
		return err
	}
	emoji.Load(map[string]any{
		"name": name, "attachmentId": attachment.Id, "teamId": r.Actor.TeamID(), "createdById": r.Actor.ID(),
	})

	// The model's hooks validate the name and the image.
	if err := r.E.App.SaveWithContext(r.Audited(reqctx.EventOptions{}), emoji); err != nil {
		return err
	}
	return respond(r, emoji, attachment, r.Actor.User)
}

func update(r *service.Request, b api.Body) error {
	id, err := b.UUID("id")
	if err != nil {
		return err
	}
	attachmentID, err := b.UUID("attachmentId")
	if err != nil {
		return err
	}

	// As in Node, the emoji is found and authorized before the attachment, so
	// a missing or forbidden emoji is reported before any attachment error.
	var emoji, attachment *core.Record
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		if emoji, err = authorized(r, tx, dbx.HashExp{"id": id}, "update"); err != nil {
			return err
		}
		if attachment, err = usableAttachment(r, tx, attachmentID); err != nil {
			return err
		}
		old := emoji.GetString("attachmentId")
		emoji.Set("attachmentId", attachment.Id)
		emoji.Set("createdById", r.Actor.ID())
		if err := tx.SaveWithContext(r.Ctx, emoji); err != nil {
			return err
		}
		if old == attachment.Id {
			return nil
		}

		// The replaced image goes, with its file.
		return files.DeleteAttachment(tx, files.DeleteAttachmentProps{TeamID: emoji.GetString("teamId"), AttachmentID: old})
	})
	if err != nil {
		return err
	}
	return respond(r, emoji, attachment, r.Actor.User)
}

func remove(r *service.Request, b api.Body) error {
	id, err := b.UUID("id")
	if err != nil {
		return err
	}
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		emoji, err := authorized(r, tx, dbx.HashExp{"id": id}, "delete")
		if err != nil {
			return err
		}

		// The model's hook deletes the image.
		return tx.DeleteWithContext(r.Audited(reqctx.EventOptions{}), emoji)
	})
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{"success": true})
}

// redirect is emojis.redirect: a redirect to a signed URL of the emoji's
// image, for the workspace or for readers of a share of the same workspace.
func redirect(cfg auth.Config, fc files.Config) func(e *core.RequestEvent) error {
	return func(e *core.RequestEvent) error {
		q := e.Request.URL.Query()
		id, ok := urls.CanonicalUUID(q.Get("id"))
		if !ok {
			return api.ValidationError("id: Invalid UUID")
		}
		shareID := q.Get("shareId")
		if shareID != "" && !shares.ValidID(shareID) {
			return api.ValidationError("shareId: Must be a valid UUID or share slug")
		}
		emoji, err := findEmoji(e.App, dbx.HashExp{"id": id})
		if err != nil {
			return err
		}

		if shareID != "" {
			// A looser check, as in Node: an emoji id and a published share
			// of the same workspace.
			team, err := auth.TeamForRequest(e, cfg)
			if err != nil {
				return err
			}
			teamID := ""
			if team != nil {
				teamID = team.Id
			}
			share, err := shares.LoadPublic(e.App, shareID, teamID)
			if err != nil {
				return err
			}
			if share.Share.GetString("teamId") != emoji.GetString("teamId") {
				return api.AuthorizationError()
			}
		} else {
			user, team := auth.CurrentUser(e)
			if user == nil || !policy.CanEmoji(policy.NewActor(user, team), "read", emoji) {
				return api.AuthorizationError()
			}
		}

		attachment, err := e.App.FindRecordById("attachments", emoji.GetString("attachmentId"))
		if errors.Is(err, sql.ErrNoRows) {
			return api.NotFoundError()
		}
		if err != nil {
			return err
		}
		url, err := fc.SignedURL(attachment.GetString("key"), files.DefaultSignedURLExpires)
		if err != nil {
			return err
		}
		e.Response.Header().Set("Cache-Control",
			fmt.Sprintf("max-age=%d, immutable", int(files.SignedURLMinimumLifetime(files.DefaultSignedURLExpires).Seconds())))
		return e.Redirect(http.StatusFound, url)
	}
}
