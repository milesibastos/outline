package present

import (
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
	"github.com/milesibastos/outline/pocketbase/records"
)

// Templates renders templates as presentTemplate.
func (p *Presenter) Templates(templates []*core.Record) ([]map[string]any, error) {
	var userIDs []string
	for _, t := range templates {
		userIDs = append(userIDs, t.GetString("createdById"), t.GetString("lastModifiedById"))
	}
	users, err := ByID(p.App, "users", userIDs)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, len(templates))
	for i, t := range templates {
		path := urls.TemplatePath(t.GetString("title"), t.GetString("urlId"))
		data := records.JSON(t, "content")
		if data == nil {
			data = content.Empty
		}
		out[i] = map[string]any{
			"id":           t.Id,
			"url":          path,
			"path":         path,
			"urlId":        t.GetString("urlId"),
			"title":        t.GetString("title"),
			"data":         data,
			"icon":         Nullable(t.GetString("icon")),
			"color":        Nullable(t.GetString("color")),
			"createdAt":    Time(t.GetDateTime("createdAt")),
			"createdBy":    User(users[t.GetString("createdById")]),
			"updatedAt":    Time(t.GetDateTime("updatedAt")),
			"updatedBy":    User(users[t.GetString("lastModifiedById")]),
			"deletedAt":    Time(t.GetDateTime("deletedAt")),
			"publishedAt":  Time(t.GetDateTime("publishedAt")),
			"fullWidth":    t.GetBool("fullWidth"),
			"collectionId": Nullable(t.GetString("outlineCollectionId")),
		}
	}
	return out, nil
}
