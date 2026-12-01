package auth

import (
	"database/sql"
	"errors"
	"net/url"
	"strings"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
)

// teamForHost is getTeamFromContext in server/utils/passport.ts. In a
// self-hosted deployment it is the newest workspace; when cloud hosted it is
// the workspace whose custom domain or subdomain the request came from.
// It returns nil when there is none.
func teamForHost(app core.App, cfg Config, host string) (*core.Record, error) {
	team := &core.Record{}
	q := app.RecordQuery("teams").AndWhere(dbx.HashExp{"deletedAt": ""}).Limit(1)

	if !cfg.CloudHosted {
		q = q.OrderBy("createdAt DESC")
	} else {
		base := ""
		if u, err := url.Parse(cfg.URL); err == nil {
			base = strings.ToLower(u.Hostname())
		}
		switch {
		case host == "" || host == base:
			return nil, nil
		case base != "" && strings.HasSuffix(host, "."+base):
			subdomain := strings.TrimSuffix(host, "."+base)
			q = q.AndWhere(dbx.HashExp{"subdomain": subdomain})
		default:
			q = q.AndWhere(dbx.HashExp{"domain": host})
		}
	}

	err := q.One(team)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return team, nil
}
