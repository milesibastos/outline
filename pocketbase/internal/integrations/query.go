package integrations

import (
	"database/sql"
	"errors"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
)

// Query selects the service's integrations of the team, or of every team
// when it is empty, that are not deleted.
func Query(app core.App, service, teamID string) *dbx.SelectQuery {
	q := app.RecordQuery(Collection).AndWhere(dbx.HashExp{"service": service, "deletedAt": ""})
	if teamID != "" {
		q.AndWhere(dbx.HashExp{"teamId": teamID})
	}
	return q
}

// Find is the integrations Query selects that match where.
func Find(app core.App, service, teamID string, where dbx.Expression) ([]*core.Record, error) {
	var list []*core.Record
	return list, Query(app, service, teamID).AndWhere(where).All(&list)
}

// FindOne is the first of them, or nil.
func FindOne(app core.App, service, teamID string, where dbx.Expression) (*core.Record, error) {
	rec := &core.Record{}
	err := Query(app, service, teamID).AndWhere(where).Limit(1).One(rec)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return rec, err
}

// Authenticated matches integrations whose authentication exists.
var Authenticated = dbx.NewExp("[[authenticationId]] IN (SELECT [[id]] FROM {{" + AuthenticationsCollection + "}})")

// IntegrationAuthentication is the integration's decrypted authentication,
// or nil when it has none.
func IntegrationAuthentication(app core.App, secretKey string, integration *core.Record) (*Authentication, error) {
	id := integration.GetString("authenticationId")
	if id == "" {
		return nil, nil
	}
	rec, err := app.FindRecordById(AuthenticationsCollection, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return LoadAuthentication(rec, secretKey)
}

// Pending matches the user's IntegrationAuthentications of the service
// that a connect endpoint left for a self-hosted instance: with the
// instance's OAuth app and no token yet.
func Pending(service, userID, teamID string) dbx.HashExp {
	return dbx.HashExp{"service": service, "userId": userID, "teamId": teamID, "token": ""}
}

// PendingAuthentication is the first of them, or nil.
func PendingAuthentication(app core.App, service, userID, teamID string) (*core.Record, error) {
	rec := &core.Record{}
	err := app.RecordQuery(AuthenticationsCollection).AndWhere(Pending(service, userID, teamID)).Limit(1).One(rec)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return rec, err
}
