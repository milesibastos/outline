package content

import (
	"strings"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/list"
)

// SignAttachments is TextHelper.attachmentsToSignedUrls: the redirect URLs
// of the team's attachments in text are replaced by sign(key).
func SignAttachments(app core.App, text, teamID string, sign func(key string) (string, error)) (string, error) {
	var ids []string
	for _, m := range attachmentRedirectRe.FindAllStringSubmatch(text, -1) {
		ids = append(ids, strings.ToLower(m[1]))
	}
	if len(ids) == 0 {
		return text, nil
	}
	var attachments []*core.Record
	err := app.RecordQuery("attachments").
		AndWhere(dbx.In("id", list.ToInterfaceSlice(list.ToUniqueStringSlice(ids))...)).
		AndWhere(dbx.HashExp{"teamId": teamID}).
		All(&attachments)
	if err != nil {
		return "", err
	}
	for _, a := range attachments {
		signed, err := sign(a.GetString("key"))
		if err != nil {
			return "", err
		}
		text = strings.ReplaceAll(text, "/api/attachments.redirect?id="+a.Id, signed)
	}
	return text, nil
}
