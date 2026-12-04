package slack

import (
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"strings"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/documents"
	"github.com/milesibastos/outline/pocketbase/internal/integrations"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

// The hooks of plugins/slack/server/api/hooks.ts. Slack calls them without
// a session; each checks the verification token and finds the Outline user
// from the Slack workspace and user ids.

func (p *plugin) bindRoutes(se *core.ServeEvent) {
	g := se.Router.Group("/api").Bind(api.Envelope())
	g.POST("/hooks.unfurl", p.unfurl)
	g.POST("/hooks.interactive", p.interactive)
	g.POST("/hooks.slack", p.command)
	p.bindConnect(se)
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

// request is the Request of a hook, made as the Slack user's Outline user.
func (p *plugin) request(e *core.RequestEvent, user, team *core.Record) *service.Request {
	return service.NewRequestAs(e, p.deps, user, team, auth.AuthTypeSlack)
}

// --- hooks.unfurl ----------------------------------------------------------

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
	token, err := b.Required("token")
	if err != nil {
		return err
	}
	serviceTeamID, err := b.Required("team_id")
	if err != nil {
		return err
	}
	ev, ok, err := api.Get[api.Body](b, "event")
	if err != nil || !ok {
		return api.ValidationError("event: Required")
	}
	var fields [3]string
	for i, key := range []string{"channel", "message_ts", "user"} {
		if fields[i], err = ev.Required(key); err != nil {
			return err
		}
	}
	channel, messageTS, serviceUserID := fields[0], fields[1], fields[2]
	links, ok, err := api.Get[[]api.Body](ev, "links")
	if err != nil || !ok {
		return api.ValidationError("links: Required")
	}
	linkURLs := make([]string, len(links))
	for i, l := range links {
		if linkURLs[i], err = l.Required("url"); err != nil {
			return err
		}
	}
	if err := p.verifyToken(token); err != nil {
		return err
	}

	// Without a user or a command integration there is nothing to answer,
	// and the Node route sets no body.
	user, team, err := findUser(e.App, serviceTeamID, serviceUserID)
	if err != nil {
		return err
	}
	if user == nil {
		e.App.Logger().Debug("No user found for Slack user ID", "providerId", serviceUserID)
		return api.NotFoundError()
	}
	commandToken, err := p.commandToken(e.App, team.Id)
	if err != nil {
		return err
	}
	if commandToken == "" {
		e.App.Logger().Debug("No Slack command integration found for team", "teamId", team.Id)
		return api.NotFoundError()
	}

	r := p.request(e, user, team)
	unfurls := map[string]any{}
	for _, link := range linkURLs {
		u, err := p.unfurlLink(r, link)
		if err != nil {
			return err
		}
		if u != nil {
			unfurls[link] = u
		}
	}
	err = p.post(r.Ctx, "chat.unfurl", commandToken, map[string]any{
		"channel": channel, "ts": messageTS, "unfurls": unfurls,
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
	doc, err := documents.FindReadable(r, slug)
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
		if c := collectionRecord(doc); c != nil && c.GetString("color") != "" {
			u["color"] = c.GetString("color")
		}
		return u, nil
	}

	comment, err := auth.LiveRecord(r.E.App, "comments", commentID)
	if err != nil || comment == nil || comment.GetString("documentId") != doc.Id {
		return nil, err
	}
	// As comment.createdBy (paranoid: false), a deleted author keeps their name.
	name := ""
	author, err := r.E.App.FindRecordById("users", comment.GetString("createdById"))
	switch {
	case err == nil:
		name = author.GetString("name")
	case !errors.Is(err, sql.ErrNoRows):
		return nil, err
	}
	text, err := p.deps.Content.ProsemirrorToPlainText(r.Ctx, content.Data(comment.GetString("data")))
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"title": p.cfg.Translator.T(r.Actor.User, "Comment by {{ author }} on “{{ title }}”", "author", name, "title", doc.GetString("title")),
		"text":  text,
	}, nil
}

// commandToken is the decrypted token of the team's newest Slack command
// integration with an authentication (the withAuthentication scope), or ""
// when there is none.
func (p *plugin) commandToken(app core.App, teamID string) (string, error) {
	rec := &core.Record{}
	err := app.RecordQuery(integrations.Collection).
		AndWhere(dbx.HashExp{"service": Service, "type": policy.IntegrationTypeCommand, "teamId": teamID, "deletedAt": ""}).
		AndWhere(dbx.NewExp("[[authenticationId]] IN (SELECT [[id]] FROM {{" + integrations.AuthenticationsCollection + "}})")).
		OrderBy("createdAt DESC").Limit(1).One(rec)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return integrations.AuthenticationToken(app, p.deps.SecretKey, rec.GetString("authenticationId"))
}

// --- hooks.interactive -----------------------------------------------------

// interactive answers the "Post to Channel" button of a search result with
// the document, posted in the channel, when the Slack user may read it.
func (p *plugin) interactive(e *core.RequestEvent) error {
	b, err := api.ReadBody(e)
	if err != nil {
		return err
	}
	raw, err := b.Required("payload")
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
	err = json.Unmarshal([]byte(raw), &payload)
	if err != nil ||
		payload.Type == nil || payload.CallbackID == nil || payload.Token == nil ||
		(payload.User != nil && payload.User.ID == nil) || (payload.Team != nil && payload.Team.ID == nil) {
		// The raw payload carries the verification token, so it is not logged.
		e.App.Logger().Error("Failed to parse Slack interactive payload", "error", err, "size", len(raw))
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
		reply, err := p.notLinkedReply(e.App, *payload.Team.ID)
		if err != nil {
			return err
		}
		reply["replace_original"] = false
		return api.OK(e, reply)
	}
	r := p.request(e, user, team)
	doc, err := documents.FindReadable(r, *payload.CallbackID)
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
	var fields [3]string
	for i, key := range []string{"token", "team_id", "user_id"} {
		if fields[i], err = b.Required(key); err != nil {
			return err
		}
	}
	token, serviceTeamID, serviceUserID := fields[0], fields[1], fields[2]
	text, err := b.String("text")
	if err != nil {
		return err
	}
	if err := p.verifyToken(token); err != nil {
		return err
	}
	user, team, err := findUser(e.App, serviceTeamID, serviceUserID)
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
		reply, err := p.notLinkedReply(e.App, serviceTeamID)
		if err != nil {
			return err
		}
		return api.OK(e, reply)
	}

	r := p.request(e, user, team)
	results, total, err := documents.SearchForUser(r, text, searchLimit)
	if err != nil {
		return err
	}
	if err := documents.CreateSearchQuery(r, text, total); err != nil {
		return err
	}
	if len(results) == 0 {
		return api.OK(e, map[string]any{"text": tr.T(user, "No results for “{{ term }}”", "term", text)})
	}

	lowered := strings.ToLower(text)
	attachments := make([]any, len(results))
	for i, res := range results {
		// A query found in the title shows the summary rather than the snippet.
		context := res.Context
		if strings.Contains(strings.ToLower(res.Document.GetString("title")), lowered) {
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

// --- Finding Outline users from Slack ids ------------------------------------

// firstID runs queries in order and returns the id the first one finds, or
// "" when none does.
func firstID(app core.App, params dbx.Params, queries ...string) (string, error) {
	for _, q := range queries {
		var id string
		err := app.DB().NewQuery(q).Bind(params).Row(&id)
		if err == nil {
			return id, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return "", err
		}
	}
	return "", nil
}

// findTeam is findTeamForRequest: the workspace that signs in with the
// Slack workspace, or else one with a Slack account linked from it. It
// returns nil when there is none.
func findTeam(app core.App, serviceTeamID string) (*core.Record, error) {
	id, err := firstID(app, dbx.Params{"team": serviceTeamID}, `
		SELECT t.id FROM authentication_providers ap
		JOIN teams t ON t.id = ap.teamId AND t.deletedAt = ''
		WHERE ap.name = 'slack' AND ap.providerId = {:team}
		LIMIT 1`, `
		SELECT t.id FROM integrations i
		JOIN teams t ON t.id = i.teamId AND t.deletedAt = ''
		WHERE i.service = 'slack' AND i.type = 'linkedAccount' AND i.deletedAt = ''
			AND json_extract(i.settings, '$.slack.serviceTeamId') = {:team}
		LIMIT 1`)
	if id == "" || err != nil {
		return nil, err
	}
	return app.FindRecordById("teams", id)
}

// findUser is findUserForRequest: the active user who linked the Slack
// account, or else the one who signs in with it, with their workspace. It
// returns nils when there is none.
func findUser(app core.App, serviceTeamID, serviceUserID string) (user, team *core.Record, err error) {
	id, err := firstID(app, dbx.Params{"team": serviceTeamID, "user": serviceUserID}, `
		SELECT u.id FROM integrations i
		JOIN users u ON u.id = i.userId AND u.suspendedAt = '' AND u.deletedAt = ''
		JOIN teams t ON t.id = i.teamId AND t.deletedAt = ''
		WHERE i.service = 'slack' AND i.type = 'linkedAccount' AND i.deletedAt = ''
			AND json_extract(i.settings, '$.slack.serviceTeamId') = {:team}
			AND json_extract(i.settings, '$.slack.serviceUserId') = {:user}
		ORDER BY i.createdAt DESC LIMIT 1`, `
		SELECT u.id FROM user_authentications ua
		JOIN authentication_providers ap ON ap.id = ua.authenticationProviderId
			AND ap.name = 'slack' AND ap.providerId = {:team}
		JOIN users u ON u.id = ua.userId AND u.suspendedAt = '' AND u.deletedAt = ''
		JOIN teams t ON t.id = u.teamId AND t.deletedAt = ''
		WHERE ua.providerId = {:user}
		ORDER BY ua.createdAt DESC LIMIT 1`)
	if id == "" || err != nil {
		return nil, nil, err
	}
	if user, err = app.FindRecordById("users", id); err != nil {
		return nil, nil, err
	}
	team, err = app.FindRecordById("teams", user.GetString("teamId"))
	return user, team, err
}
