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
	"regexp"
	"slices"
	"strings"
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

const (
	collection = "emojis"

	// maxNameLength is EmojiValidation.maxNameLength.
	maxNameLength = 25
	// maxFileSize is AttachmentValidation.emojiMaxFileSize (1 MB).
	maxFileSize = 1_000_000
)

// nameChars is EmojiValidation.allowedNameCharacters.
var nameChars = regexp.MustCompile(`^[a-z0-9_]*$`)

// contentTypes is AttachmentValidation.emojiContentTypes.
var contentTypes = []string{"image/png", "image/webp", "image/gif", "image/jpeg", "image/jpg"}

// Register binds the emojis.* endpoints. files signs the image downloads of
// emojis.redirect. The app must audit Audited (events.Register).
func Register(app core.App, deps service.Deps, files files.Config) {
	routes := []service.Route{
		{Name: "emojis.info", Fn: info},
		{Name: "emojis.list", Fn: list},
		{Name: "emojis.create", Fn: create, Limit: &service.Limit{Requests: 25, Window: time.Minute}},
		{Name: "emojis.update", Fn: update},
		{Name: "emojis.delete", Fn: remove},
	}
	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		service.Bind(se.Router, deps, routes)
		se.Router.GET("/api/emojis.redirect", redirect(deps.Auth, files)).
			Bind(api.Envelope(), auth.OptionalUser(deps.Auth))
		return se.Next()
	})
}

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
		"data":     present.Emoji(emoji, attachment, createdBy),
		"policies": policy.EmojiPolicies(r.Actor, []*core.Record{emoji}),
	})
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

// authorized is findEmoji by id followed by authorize(user, action, emoji).
func authorized(r *service.Request, app core.App, id, action string) (*core.Record, error) {
	emoji, err := findEmoji(app, dbx.HashExp{"id": id})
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
	emoji, err := findEmoji(r.E.App, where)
	if err != nil {
		return err
	}
	if !policy.CanEmoji(r.Actor, "read", emoji) {
		return api.AuthorizationError()
	}
	attachments, users, err := related(r.E.App, []*core.Record{emoji})
	if err != nil {
		return err
	}
	return respond(r, emoji, attachments[emoji.GetString("attachmentId")], users[emoji.GetString("createdById")])
}

// likeEscaper escapes LIKE's wildcards for ESCAPE '\' (QueryHelper.likeContains).
var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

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
		// SQLite's LIKE ignores ASCII case, as Postgres's iLike.
		where = dbx.And(where, dbx.NewExp(`[[name]] LIKE {:query} ESCAPE '\'`,
			dbx.Params{"query": "%" + likeEscaper.Replace(query) + "%"}))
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
		data[i] = present.Emoji(e, attachments[e.GetString("attachmentId")], users[e.GetString("createdById")])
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
		return nil, api.ValidationError("Emoji is too large – the maximum size is 1 MB")
	}
	return attachment, nil
}

// checkUniqueAttachment is Emoji's checkUniqueAttachment hook: an image is
// one emoji's only.
func checkUniqueAttachment(app core.App, emoji *core.Record) error {
	n, err := app.CountRecords(collection, dbx.HashExp{"attachmentId": emoji.GetString("attachmentId")},
		dbx.Not(dbx.HashExp{"id": emoji.Id}))
	if err != nil {
		return err
	}
	if n > 0 {
		return api.ValidationError("Attachment is already used by another emoji")
	}
	return nil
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

	var emoji, attachment *core.Record
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		if attachment, err = usableAttachment(r, tx, attachmentID); err != nil {
			return err
		}
		// The Emoji model's name validation and checkUniqueName hook.
		if !nameChars.MatchString(name) {
			return api.ValidationError("emoji name can only contain lowercase letters, numbers, and underscores")
		}
		n, err := tx.CountRecords(collection, dbx.HashExp{"name": name, "teamId": r.Actor.TeamID()})
		if err != nil {
			return err
		}
		if n > 0 {
			return api.ValidationError("Emoji with name %q already exists.", name)
		}
		if emoji, err = records.NewIn(tx, collection); err != nil {
			return err
		}
		emoji.Load(map[string]any{
			"name": name, "attachmentId": attachment.Id, "teamId": r.Actor.TeamID(), "createdById": r.Actor.ID(),
		})
		if err := checkUniqueAttachment(tx, emoji); err != nil {
			return err
		}
		return tx.SaveWithContext(r.Audited(reqctx.EventOptions{}), emoji)
	})
	if err != nil {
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

	var emoji, attachment *core.Record
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		if emoji, err = authorized(r, tx, id, "update"); err != nil {
			return err
		}
		if attachment, err = usableAttachment(r, tx, attachmentID); err != nil {
			return err
		}
		old := emoji.GetString("attachmentId")
		emoji.Set("attachmentId", attachment.Id)
		emoji.Set("createdById", r.Actor.ID())
		if old != attachment.Id {
			if err := checkUniqueAttachment(tx, emoji); err != nil {
				return err
			}
		}
		if err := tx.SaveWithContext(r.Ctx, emoji); err != nil {
			return err
		}
		if old == attachment.Id {
			return nil
		}
		// The replaced image goes with its file.
		return deleteAttachment(tx, old)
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
		emoji, err := authorized(r, tx, id, "delete")
		if err != nil {
			return err
		}
		if err := tx.DeleteWithContext(r.Audited(reqctx.EventOptions{}), emoji); err != nil {
			return err
		}
		// Emoji's deleteAttachment hook.
		return deleteAttachment(tx, emoji.GetString("attachmentId"))
	})
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{"success": true})
}

// deleteAttachment deletes an attachment, whose file the files package
// removes, if it still exists.
func deleteAttachment(app core.App, id string) error {
	attachment, err := app.FindRecordById("attachments", id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return app.Delete(attachment)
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
		if err != nil {
			return api.NotFoundError()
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
