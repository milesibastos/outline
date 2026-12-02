package slack

import (
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"strings"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/documents"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
	"github.com/milesibastos/outline/pocketbase/records"
)

// The hooks of plugins/slack/server/api/hooks.ts. Slack calls them without
// a session; each checks the verification token and finds the Outline user
// from the Slack workspace and user ids.

func (p *plugin) bindRoutes(se *core.ServeEvent) {
	g := se.Router.Group("/api").Bind(api.Envelope())
	g.POST("/hooks.unfurl", p.unfurl)
	g.POST("/hooks.interactive", p.interactive)
	g.POST("/hooks.slack", p.command)
	se.Router.GET("/auth/slack.post", p.connect).Bind(api.Envelope(), auth.OptionalUser(p.deps.Auth))
}

// verifyToken is verifySlackToken.
func (p *plugin) verifyToken(token string) error {
	if p.cfg.VerificationToken == "" {
		return api.AuthenticationError("SLACK_VERIFICATION_TOKEN is not present in environment")
	}
	if subtle.ConstantTimeCompare([]byte(p.cfg.VerificationToken), []byte(token)) != 1 {
		return api.AuthenticationError("Invalid token")
	}
	return nil
}

// requiredStrings reads string keys that must be sent, failing as the
// zod schema does.
func requiredStrings(b api.Body, keys ...string) ([]string, error) {
	out := make([]string, len(keys))
	for i, k := range keys {
		v, ok, err := api.Get[string](b, k)
		if err != nil || !ok {
			return nil, api.ValidationError("body.%s: Invalid input: expected string", k)
		}
		out[i] = v
	}
	return out, nil
}

// --- hooks.unfurl ----------------------------------------------------------

type unfurlEvent struct {
	Channel   *string `json:"channel"`
	MessageTS *string `json:"message_ts"`
	User      *string `json:"user"`
	Links     []struct {
		URL *string `json:"url"`
	} `json:"links"`
}

// unfurl answers a link to Outline shared in Slack (the link_shared event)
// with a preview of each document the Slack user may read, through the
// workspace's command integration. It also answers Slack's URL
// verification handshake.
func (p *plugin) unfurl(e *core.RequestEvent) error {
	b, err := api.ReadBody(e)
	if err != nil {
		return err
	}
	if challenge, ok, _ := api.Get[string](b, "challenge"); ok {
		return api.OK(e, map[string]any{"challenge": challenge})
	}
	fields, err := requiredStrings(b, "token", "team_id")
	if err != nil {
		return err
	}
	ev, ok, err := api.Get[unfurlEvent](b, "event")
	if err != nil || !ok || ev.Channel == nil || ev.MessageTS == nil || ev.User == nil || ev.Links == nil {
		return api.ValidationError("body.event: Invalid input")
	}
	for _, l := range ev.Links {
		if l.URL == nil {
			return api.ValidationError("body.event.links: Invalid input")
		}
	}
	if err := p.verifyToken(fields[0]); err != nil {
		return err
	}

	// Without a user or a command integration there is nothing to answer,
	// and the Node route sets no body.
	user, team, err := findUser(e.App, fields[1], *ev.User)
	if err != nil {
		return err
	}
	if user == nil {
		e.App.Logger().Debug("No user found for Slack user ID", "providerId", *ev.User)
		return api.NotFoundError()
	}
	integration, token, err := p.commandIntegration(e.App, team.Id)
	if err != nil {
		return err
	}
	if integration == nil {
		e.App.Logger().Debug("No Slack command integration found for team", "teamId", team.Id)
		return api.NotFoundError()
	}

	r := service.NewRequestAs(e, p.deps, user, team, "slack")
	unfurls := map[string]any{}
	for _, l := range ev.Links {
		u, err := p.unfurlLink(r, *l.URL)
		if err != nil {
			return err
		}
		if u != nil {
			unfurls[*l.URL] = u
		}
	}
	err = p.post(r.Ctx, "chat.unfurl", token, map[string]any{
		"channel": *ev.Channel, "ts": *ev.MessageTS, "unfurls": unfurls,
	})
	if err != nil {
		return err
	}
	return api.OK(e, map[string]any{"success": true})
}

// unfurlLink is the preview of one link: the document's title and summary,
// or the comment the link points to. It is nil when the link is not to a
// document the user may read, or to a comment of it.
func (p *plugin) unfurlLink(r *service.Request, link string) (map[string]any, error) {
	slug := urls.ParseDocumentSlug(p.deps.Auth.URL, link)
	if slug == "" {
		return nil, nil
	}
	doc, err := p.readableDocument(r, slug)
	if doc == nil || err != nil {
		return nil, err
	}
	commentID := ""
	if _, query, ok := strings.Cut(link, "?"); ok {
		values, _ := url.ParseQuery(query)
		commentID = values.Get("commentId")
	}
	if commentID == "" {
		summary, err := p.summary(r.Ctx, doc.Record)
		if err != nil {
			return nil, err
		}
		u := map[string]any{"title": doc.GetString("title"), "text": summary}
		if doc.Collection != nil && doc.Collection.GetString("color") != "" {
			u["color"] = doc.Collection.GetString("color")
		}
		return u, nil
	}

	comment, err := auth.LiveRecord(r.E.App, "comments", commentID)
	if err != nil || comment == nil || comment.GetString("documentId") != doc.Id {
		return nil, err
	}
	author, err := auth.LiveRecord(r.E.App, "users", comment.GetString("createdById"))
	if err != nil {
		return nil, err
	}
	text, err := p.deps.Content.ProsemirrorToPlainText(r.Ctx, content.Data(comment.GetString("data")))
	if err != nil {
		return nil, err
	}
	name := ""
	if author != nil {
		name = author.GetString("name")
	}
	return map[string]any{
		"title": p.cfg.Translator.T(r.Actor.User, "Comment by {{ author }} on “{{ title }}”", "author", name, "title", doc.GetString("title")),
		"text":  text,
	}, nil
}

// readableDocument is Document.findByPk(id, { userId }) followed by
// can(user, "read", document): nil when there is no such document or the
// user may not read it.
func (p *plugin) readableDocument(r *service.Request, id string) (*policy.Document, error) {
	rec, err := records.FindByPk(r.E.App, "documents", id, false)
	if rec == nil || err != nil {
		return nil, err
	}
	doc, err := policy.LoadDocument(r.E.App, r.Actor, rec)
	if err != nil || !policy.CanDocument(r.Actor, "read", doc) {
		return nil, err
	}
	return doc, nil
}

// commandIntegration is the team's newest Slack command integration, with
// its decrypted token, or nil when there is none.
func (p *plugin) commandIntegration(app core.App, teamID string) (*core.Record, string, error) {
	rec := &core.Record{}
	err := app.RecordQuery("integrations").
		AndWhere(dbx.HashExp{"service": Service, "type": policy.IntegrationTypeCommand, "teamId": teamID, "deletedAt": ""}).
		OrderBy("createdAt DESC").Limit(1).One(rec)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	token, err := authenticationToken(app, p.deps.SecretKey, rec.GetString("authenticationId"))
	if err != nil {
		return nil, "", err
	}
	return rec, token, nil
}

// --- hooks.interactive -----------------------------------------------------

// interactive answers the "Post to Channel" button of a search result with
// the document, posted in the channel, when the Slack user may read it.
func (p *plugin) interactive(e *core.RequestEvent) error {
	b, err := api.ReadBody(e)
	if err != nil {
		return err
	}
	fields, err := requiredStrings(b, "payload")
	if err != nil {
		return err
	}
	var payload struct {
		Type       *string `json:"type"`
		CallbackID *string `json:"callback_id"`
		Token      *string `json:"token"`
		User       *struct {
			ID *string `json:"id"`
		} `json:"user"`
		Team *struct {
			ID *string `json:"id"`
		} `json:"team"`
	}
	if err := json.Unmarshal([]byte(fields[0]), &payload); err != nil ||
		payload.Type == nil || payload.CallbackID == nil || payload.Token == nil ||
		(payload.User != nil && payload.User.ID == nil) || (payload.Team != nil && payload.Team.ID == nil) {
		e.App.Logger().Error("Failed to parse Slack interactive payload", "payload", fields[0])
		return api.ValidationError("Invalid payload")
	}
	if err := p.verifyToken(*payload.Token); err != nil {
		return err
	}
	if payload.User == nil || payload.Team == nil {
		return api.ValidationError("Payload must include user and team")
	}

	user, team, err := findUser(e.App, *payload.Team.ID, *payload.User.ID)
	if err != nil {
		return err
	}
	if user == nil {
		team, err := findTeam(e.App, *payload.Team.ID)
		if err != nil {
			return err
		}
		return api.OK(e, map[string]any{
			"response_type": "ephemeral", "replace_original": false, "blocks": p.userNotLinkedBlocks(team),
		})
	}
	r := service.NewRequestAs(e, p.deps, user, team, "slack")
	doc, err := p.readableDocument(r, *payload.CallbackID)
	if err != nil {
		return err
	}
	if doc == nil {
		return api.OK(e, map[string]any{
			"response_type": "ephemeral", "replace_original": false,
			"text": p.cfg.Translator.T(user, "You do not have access to this document"),
		})
	}
	attachment, err := p.messageAttachment(r.Ctx, doc.Record, team, collectionRecord(doc), "", nil)
	if err != nil {
		return err
	}
	return api.OK(e, map[string]any{
		"response_type": "in_channel", "replace_original": false, "attachments": []any{attachment},
	})
}

// collectionRecord is document.collection, nil for a document without one.
func collectionRecord(doc *policy.Document) *core.Record {
	if doc.Collection == nil {
		return nil
	}
	return doc.Collection.Record
}

// --- hooks.slack -----------------------------------------------------------

// searchLimit is how many documents the /outline command returns.
const searchLimit = 5

// command answers the /outline command: a search of the workspace as the
// Slack user, or the help text.
func (p *plugin) command(e *core.RequestEvent) error {
	b, err := api.ReadBody(e)
	if err != nil {
		return err
	}
	fields, err := requiredStrings(b, "token", "team_id", "user_id")
	if err != nil {
		return err
	}
	text, err := b.String("text")
	if err != nil {
		return err
	}
	if err := p.verifyToken(fields[0]); err != nil {
		return err
	}
	user, team, err := findUser(e.App, fields[1], fields[2])
	if err != nil {
		return err
	}
	tr := p.cfg.Translator

	if trimmed := strings.TrimSpace(text); trimmed == "" || trimmed == "help" {
		return api.OK(e, map[string]any{
			"response_type": "ephemeral",
			"text":          tr.T(user, "How to use {{ command }}", "command", "/outline"),
			"attachments": []any{map[string]any{
				"text": tr.T(user, "To search your workspace, use {{ command }}.\nType {{ command2 }} help to display this help text.",
					"command", "/outline keyword", "command2", "/outline"),
			}},
		})
	}
	if user == nil {
		team, err := findTeam(e.App, fields[1])
		if err != nil {
			return err
		}
		return api.OK(e, map[string]any{"response_type": "ephemeral", "blocks": p.userNotLinkedBlocks(team)})
	}

	r := service.NewRequestAs(e, p.deps, user, team, "slack")
	results, total, err := documents.SearchForUser(r, text, searchLimit)
	if err != nil {
		return err
	}
	if err := recordSearch(e.App, user, text, total); err != nil {
		return err
	}
	if len(results) == 0 {
		return api.OK(e, map[string]any{"text": tr.T(user, "No results for “{{ term }}”", "term", text)})
	}

	inTitle := regexp.MustCompile(regexp.QuoteMeta(strings.ToLower(text)))
	attachments := make([]any, len(results))
	for i, res := range results {
		context := res.Context
		if inTitle.MatchString(strings.ToLower(res.Document.GetString("title"))) {
			context = ""
		}
		var actions []action
		if p.cfg.MessageActions {
			actions = []action{{Name: "post", Text: tr.T(user, "Post to Channel"), Type: "button", Value: res.Document.Id}}
		}
		if attachments[i], err = p.messageAttachment(r.Ctx, res.Document.Record, team, collectionRecord(res.Document), context, actions); err != nil {
			return err
		}
	}
	return api.OK(e, map[string]any{
		"text":        tr.T(user, "This is what we found for “{{ term }}”", "term", text),
		"attachments": attachments,
	})
}

// recordSearch saves the search as SearchQuery.create does, with the slack
// source.
func recordSearch(app core.App, user *core.Record, query string, results int) error {
	rec, err := records.NewIn(app, "search_queries")
	if err != nil {
		return err
	}
	rec.Set("userId", user.Id)
	rec.Set("teamId", user.GetString("teamId"))
	rec.Set("source", "slack")
	rec.Set("query", query)
	rec.Set("results", results)
	return app.Save(rec)
}

// --- Finding Outline users from Slack ids ------------------------------------

// findTeam is findTeamForRequest: the workspace that signs in with the
// Slack workspace, or else one with a Slack account linked from it.
func findTeam(app core.App, serviceTeamID string) (*core.Record, error) {
	var id string
	err := app.DB().NewQuery(`
		SELECT t.id FROM authentication_providers ap
		JOIN teams t ON t.id = ap.teamId AND t.deletedAt = ''
		WHERE ap.name = 'slack' AND ap.providerId = {:team}
		UNION ALL
		SELECT * FROM (
			SELECT t.id FROM integrations i
			JOIN teams t ON t.id = i.teamId AND t.deletedAt = ''
			WHERE i.service = 'slack' AND i.type = 'linkedAccount' AND i.deletedAt = ''
				AND json_extract(i.settings, '$.slack.serviceTeamId') = {:team}
			LIMIT 1
		)
		LIMIT 1`).Bind(dbx.Params{"team": serviceTeamID}).Row(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return app.FindRecordById("teams", id)
}

// findUser is findUserForRequest: the active user who linked the Slack
// account, or else the one who signs in with it, with their workspace. It
// returns nils when there is none.
func findUser(app core.App, serviceTeamID, serviceUserID string) (user, team *core.Record, err error) {
	var id string
	err = app.DB().NewQuery(`
		SELECT * FROM (
			SELECT u.id FROM integrations i
			JOIN users u ON u.id = i.userId AND u.suspendedAt = '' AND u.deletedAt = ''
			JOIN teams t ON t.id = i.teamId AND t.deletedAt = ''
			WHERE i.service = 'slack' AND i.type = 'linkedAccount' AND i.deletedAt = ''
				AND json_extract(i.settings, '$.slack.serviceTeamId') = {:team}
				AND json_extract(i.settings, '$.slack.serviceUserId') = {:user}
			ORDER BY i.createdAt DESC LIMIT 1
		)
		UNION ALL
		SELECT * FROM (
			SELECT u.id FROM user_authentications ua
			JOIN authentication_providers ap ON ap.id = ua.authenticationProviderId
				AND ap.name = 'slack' AND ap.providerId = {:team}
			JOIN users u ON u.id = ua.userId AND u.suspendedAt = '' AND u.deletedAt = ''
			JOIN teams t ON t.id = u.teamId AND t.deletedAt = ''
			WHERE ua.providerId = {:user}
			ORDER BY ua.createdAt DESC LIMIT 1
		)
		LIMIT 1`).Bind(dbx.Params{"team": serviceTeamID, "user": serviceUserID}).Row(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	if user, err = app.FindRecordById("users", id); err != nil {
		return nil, nil, err
	}
	team, err = app.FindRecordById("teams", user.GetString("teamId"))
	return user, team, err
}
