package slack

import (
	"context"
	"math"
	"regexp"
	"slices"
	"strings"

	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

// action is a button on a message attachment.
type action struct {
	Type  string `json:"type"`
	Text  string `json:"text"`
	Name  string `json:"name"`
	Value string `json:"value"`
}

var boldTags = regexp.MustCompile(`</?b>`)

// messageAttachment is presentMessageAttachment: a document as a Slack
// message attachment. context is the search snippet, with matches in <b>,
// shown in Slack's bold; without one the document's summary is shown.
func (p *plugin) messageAttachment(ctx context.Context, doc, team, collection *core.Record, context string, actions []action) (map[string]any, error) {
	text := strings.ReplaceAll(boldTags.ReplaceAllString(context, "*"), "\n", "")
	if context == "" {
		var err error
		if text, err = p.summary(ctx, doc); err != nil {
			return nil, err
		}
	}
	a := map[string]any{
		"title":       displayTitle(doc),
		"title_link":  p.teamURL(team) + urls.DocumentPath(doc.GetString("title"), doc.GetString("urlId")),
		"callback_id": doc.Id,
		"text":        text,
		"ts":          int64(math.Round(float64(doc.GetDateTime("updatedAt").Time().UnixMilli()) / 1000)),
	}
	if collection != nil {
		if color := collection.GetString("color"); color != "" {
			a["color"] = color
		}
		a["footer"] = collection.GetString("name")
	}
	if actions != nil {
		a["actions"] = actions
	}
	return a, nil
}

// displayTitle is Document.displayTitle.
func displayTitle(doc *core.Record) string {
	if t := doc.GetString("title"); t != "" {
		return t
	}
	return "Untitled"
}

// summary is Document.getSummary: the stored summary, or a line of the
// document's plain text.
func (p *plugin) summary(ctx context.Context, doc *core.Record) (string, error) {
	if s := doc.GetString("summary"); s != "" {
		return s, nil
	}
	text, err := p.deps.Content.ProsemirrorToPlainText(ctx, content.Data(doc.GetString("content")))
	if err != nil {
		return "", err
	}
	lines := slices.DeleteFunc(strings.Split(text, "\n"), func(s string) bool { return s == "" })
	i := 1
	if doc.GetInt("version") != 0 {
		i = 0
	}
	if i < len(lines) {
		return lines[i], nil
	}
	return "", nil
}

// userNotLinkedBlocks is presentUserNotLinkedBlocks: the reply to a Slack
// user who has no Outline account linked, with a link to the workspace's
// Slack settings when the Slack workspace is known.
func (p *plugin) userNotLinkedBlocks(team *core.Record) []map[string]any {
	tr := p.cfg.Translator
	appName := p.cfg.AppName
	text := tr.T(nil, "It looks like you haven’t linked your {{ appName }} account to Slack yet", "appName", appName) + ". "
	if team != nil {
		text += "<" + p.teamURL(team) + "/settings/integrations/slack|" + tr.T(nil, "Link your account") + ">"
	} else {
		text += tr.T(nil, "Link your account in {{ appName }} settings to search from Slack", "appName", appName)
	}
	return []map[string]any{{
		"type": "section",
		"text": map[string]any{"type": "mrkdwn", "text": text},
	}}
}
