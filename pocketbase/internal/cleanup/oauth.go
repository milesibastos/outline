package cleanup

import (
	"context"
	"regexp"
	"strings"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/files"
)

// metadataDocumentClientIDPrefix is OAuthClientValidation's
// metadataDocumentClientIdPrefix: clients identified by the https URL of a
// client ID metadata document.
const metadataDocumentClientIDPrefix = "https://"

// DeleteDynamicOAuthClients is CleanupDynamicOAuthClientsTask. It permanently
// deletes, up to limit of each kind, deleted ones included:
//
//   - dynamically registered clients (no creator) never used within 48 hours
//     of being created, or unused for 30 days;
//   - clients identified by a metadata document, created more than 48 hours
//     ago, that no user holds a live token for, as the document is fetched
//     again on next use.
//
// Their authentications and authorization codes go with them, and so do the
// logos copied for them. It returns how many clients it deleted.
func DeleteDynamicOAuthClients(ctx context.Context, app core.App, storage *files.Storage, now time.Time, limit int) (int, error) {
	params := dbx.Params{
		"pattern":   metadataDocumentClientIDPrefix + "%",
		"neverUsed": dateTime(now.Add(-48 * time.Hour)),
		"inactive":  dateTime(now.AddDate(0, 0, -30)),
		"now":       dateTime(now),
	}
	dynamic := dbx.NewExp("[[createdById]] = '' AND [[clientId]] NOT LIKE {:pattern} AND "+
		"(([[lastActiveAt]] = '' AND [[createdAt]] < {:neverUsed}) OR ([[lastActiveAt]] != '' AND [[lastActiveAt]] < {:inactive}))", params)
	metadata := dbx.NewExp("[[clientId]] LIKE {:pattern} AND [[createdAt]] < {:neverUsed} AND NOT EXISTS ("+
		"SELECT 1 FROM {{oauth_authentications}} oa WHERE [[oa.oauthClientId]] = [[oauth_clients.id]] AND [[oa.deletedAt]] = '' "+
		"AND ([[oa.accessTokenExpiresAt]] > {:now} OR [[oa.refreshTokenExpiresAt]] > {:now}))", params)

	total := 0
	for _, where := range []dbx.Expression{dynamic, metadata} {
		var clients []*core.Record
		if err := app.RecordQuery("oauth_clients").AndWhere(where).Limit(int64(limit)).All(&clients); err != nil {
			return total, err
		}
		for _, c := range clients {
			if err := ctx.Err(); err != nil {
				return total, err
			}
			if err := app.DeleteWithContext(ctx, c); err != nil {
				return total, err
			}
			total++
			// A failed delete must not fail the cleanup, as in Outline.
			if key := oauthClientLogoKey(c.Id, c.GetString("avatarUrl")); key != "" {
				if err := storage.Delete(key); err != nil {
					app.Logger().Warn("Failed to delete OAuth client logo from storage", "key", key, "error", err)
				}
			}
		}
	}
	return total, nil
}

// logoFileName is the name of a copied logo: its SHA-256 in hex and an
// extension.
var logoFileName = regexp.MustCompile(`^[0-9a-f]{64}\.[^/]+$`)

// oauthClientLogoKey is OAuthClient.logoKeyFromUrl: the storage key of a logo
// copied for the client, when avatarURL is this installation's URL for one,
// or "".
func oauthClientLogoKey(clientID, avatarURL string) string {
	prefix := "public/oauth-clients/" + clientID + "/"
	i := strings.LastIndex(avatarURL, prefix)
	if i < 0 {
		return ""
	}
	key := avatarURL[i:]
	if !logoFileName.MatchString(key[len(prefix):]) || files.URLForKey(key) != avatarURL {
		return ""
	}
	return key
}
