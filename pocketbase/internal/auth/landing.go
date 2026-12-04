package auth

import (
	"database/sql"
	"errors"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
	"github.com/milesibastos/outline/pocketbase/records"
)

// landingPath is where a sign-in sends the user, as the end of signIn in
// server/utils/authentication.ts and GET /auth/redirect: the workspace's
// default collection when it is set and not personal; otherwise the first
// collection in the user's sidebar, on its recent documents, when the user
// has never viewed a document; otherwise /home.
func landingPath(app core.App, user, team *core.Record) (string, error) {
	if id := team.GetString("defaultCollectionId"); id != "" {
		collection, err := records.FindByPk(app, "collections", id, false)
		if err != nil {
			return "", err
		}
		if collection != nil && collection.GetString("teamId") == team.Id && collection.GetString("ownerId") == "" {
			return collectionPath(collection), nil
		}
	}

	// A user who viewed a document lands on /home, whatever the collections.
	var viewID string
	err := app.DB().Select("id").From("views").Where(dbx.HashExp{"userId": user.Id}).Limit(1).Row(&viewID)
	if !errors.Is(err, sql.ErrNoRows) {
		return "/home", err
	}
	first, err := policy.FirstCollection(app, policy.NewActor(user, team))
	if err != nil || first == nil {
		return "/home", err
	}
	return collectionPath(first) + "/recent", nil
}

func collectionPath(c *core.Record) string {
	return urls.CollectionPath(c.GetString("name"), c.GetString("urlId"))
}
