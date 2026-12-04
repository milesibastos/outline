package shares

import (
	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

// Page is what a public share page shows, as renderShare in
// server/routes/app.ts loads it.
type Page struct {
	// Share is the published share and Team its workspace.
	Share, Team *core.Record

	// Collection is the shared collection, nil for a document share.
	Collection *core.Record

	// Document is the document asked for, or the shared one, nil for a
	// collection share's root.
	Document *core.Record

	tree *node
}

// Link is a child document of a page, for its markdown form.
type Link struct {
	Title, URL string
}

// LoadPage is loadPublicShare for a share page: the share with id (a uuid
// or a urlId in team, the request's workspace from RequestTeam) and the
// document of documentSlug, "" for the share's own. It returns the API
// errors of shares.info, which the page answers with a 404.
func LoadPage(app core.App, team *core.Record, id, documentSlug string) (*Page, error) {
	ps, err := loadPublic(app, id, "", documentSlug, teamID(team))
	if err != nil {
		return nil, err
	}
	return &Page{Share: ps.share, Team: ps.team, Collection: ps.collection, Document: ps.document, tree: ps.tree}, nil
}

// URL is Share.canonicalUrl.
func (p *Page) URL(cfg auth.Config) string {
	return auth.ShareURL(cfg, p.Team, p.Share)
}

// DocumentPath is the path of the page's document under the share's URL.
func (p *Page) DocumentPath() string {
	if p.Document == nil {
		return ""
	}
	return urls.DocumentPath(p.Document.GetString("title"), p.Document.GetString("urlId"))
}

// Children are the documents a share that includes child documents lists
// under the page: for a document of a shared collection, its children,
// otherwise the children of the shared tree. Their URLs are under the
// share's URL.
func (p *Page) Children(cfg auth.Config) []Link {
	if !p.Share.GetBool("includeChildDocuments") || p.tree == nil {
		return nil
	}
	n := p.tree
	if p.Document != nil && p.Collection != nil {
		if found := n.find(p.Document.Id); found != nil {
			n = found
		}
	}
	base := p.URL(cfg)
	out := make([]Link, len(n.Children))
	for i, c := range n.Children {
		out[i] = Link{Title: c.Title, URL: base + c.URL}
	}
	return out
}

// RecordView counts a view of the share by a person, without its hooks.
// Like share.update with hooks: false, which Sequelize still saves with a
// new updatedAt, it moves the share up shares.list's default order.
func RecordView(app core.App, share *core.Record) error {
	_, err := app.DB().NewQuery("UPDATE {{" + sharesName + "}} SET [[lastAccessedAt]] = {:now}, [[updatedAt]] = {:now}, [[views]] = [[views]] + 1 WHERE [[id]] = {:id}").
		Bind(dbx.Params{"now": types.NowDateTime().String(), "id": share.Id}).
		Execute()
	return err
}
