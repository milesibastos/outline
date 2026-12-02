package oauth

import (
	"bytes"
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/security"

	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
)

// This file ports UploadOAuthClientLogoTask, RevokeDynamicOAuthClientsTask,
// TeamUpdatedProcessor and the OAuthClient hooks that delete copied logos.

// RevokeDynamicClientsTask revokes the grants of MCP clients in a team.
const RevokeDynamicClientsTask = "RevokeDynamicOAuthClientsTask"

const (
	// maxLogoSize is the largest client logo, in bytes.
	maxLogoSize = 256 * 1024
	// logoFetchTimeout is the longest a client logo may take.
	logoFetchTimeout = 5 * time.Second
)

// logoProps are UploadOAuthClientLogoTask's props.
type logoProps struct {
	// OAuthClientID is the client to update.
	OAuthClientID string `json:"oauthClientId"`
	// LogoURL is the remote logo URL the client provided.
	LogoURL string `json:"logoUrl"`
}

// keyedEnqueuer is a job queue that de-duplicates jobs by key, as
// jobs.Queue does.
type keyedEnqueuer interface {
	EnqueueWith(app core.App, name string, props any, opts jobs.Options) error
}

// scheduleLogoUpload schedules the copy of a client's logo, as
// UploadOAuthClientLogoTask.scheduleOptional does: a failure is only
// logged.
func (h *handlers) scheduleLogoUpload(app core.App, clientID, logoURL string) {
	props := logoProps{OAuthClientID: clientID, LogoURL: logoURL}
	var err error
	if q, ok := h.deps.Jobs.(keyedEnqueuer); ok {
		key := "upload-oauth-client-logo:" + clientID + ":" + security.SHA256(logoURL)
		err = q.EnqueueWith(app, UploadLogoTask, props, jobs.Options{Key: key})
	} else {
		err = h.deps.Jobs.Enqueue(app, UploadLogoTask, props)
	}
	if err != nil {
		app.Logger().Warn("Failed to schedule "+UploadLogoTask, "error", err)
	}
}

// uploadLogo is UploadOAuthClientLogoTask: it copies the logo of a
// dynamically registered or metadata document client into file storage, so
// the consent screen never loads an image from a host the client controls,
// which could track users or change the image at any time.
func (h *handlers) uploadLogo(ctx context.Context, app core.App, props logoProps) error {
	c, err := FindClient(app, props.OAuthClientID)
	if c == nil {
		return err
	}
	res, body, err := h.get(ctx, props.LogoURL, "image/png, image/jpeg, image/gif, image/webp", maxLogoSize, logoFetchTimeout)
	if err != nil {
		return err
	}
	if res.StatusCode != 200 {
		app.Logger().Info("OAuth client logo could not be fetched", "oauthClientId", c.Id, "status", res.StatusCode)
		return nil
	}
	contentType, extension := detectImageType(body)
	if contentType == "" {
		app.Logger().Info("OAuth client logo is not a supported image", "oauthClientId", c.Id)
		return nil
	}

	hash := security.SHA256(string(body))
	if strings.Contains(c.GetString("avatarUrl"), hash) {
		return nil
	}
	key := logoKeyPrefix(c.Id) + hash + "." + extension
	if err := h.cfg.Storage.StoreReader(key, bytes.NewReader(body), contentType); err != nil {
		return err
	}
	// Always the canonical URL, so the client hooks can find the key to
	// delete.
	c.Set("avatarUrl", files.URLForKey(key))
	return app.Save(c.Record)
}

// detectImageType is ImageHelper.detectType: the content type and file
// extension of a PNG, JPEG, GIF or WebP image, or empty strings.
func detectImageType(body []byte) (contentType, extension string) {
	switch {
	case bytes.HasPrefix(body, []byte("\x89PNG\r\n\x1a\n")):
		return "image/png", "png"
	case bytes.HasPrefix(body, []byte{0xff, 0xd8, 0xff}):
		return "image/jpeg", "jpg"
	case bytes.HasPrefix(body, []byte("GIF87a")), bytes.HasPrefix(body, []byte("GIF89a")):
		return "image/gif", "gif"
	case len(body) >= 12 && string(body[:4]) == "RIFF" && string(body[8:12]) == "WEBP":
		return "image/webp", "webp"
	}
	return "", ""
}

// logoKeyPrefix is OAuthClient.logoKeyPrefix: where a client's copied
// logos are stored.
func logoKeyPrefix(clientID string) string {
	return string(files.BucketPublic) + "/oauth-clients/" + clientID + "/"
}

var logoFileName = regexp.MustCompile(`^[0-9a-f]{64}\.[^/]+$`)

// logoKeyFromURL is OAuthClient.logoKeyFromUrl: the storage key of a logo
// copied for client c, or "" when avatarURL is not one. Only a URL this
// installation built can name a file to delete.
func logoKeyFromURL(clientID, avatarURL string) string {
	prefix := logoKeyPrefix(clientID)
	i := strings.LastIndex(avatarURL, prefix)
	if avatarURL == "" || i < 0 {
		return ""
	}
	key := avatarURL[i:]
	if !logoFileName.MatchString(key[len(prefix):]) || files.URLForKey(key) != avatarURL {
		return ""
	}
	return key
}

// bindLogoHooks deletes a copied logo from file storage once a client no
// longer uses it: when its avatar changes, and when it is deleted. They run
// after the change commits, and a failed delete is only logged.
func (h *handlers) bindLogoHooks(app core.App) {
	deleteLogo := func(e *core.RecordEvent, avatarURL string) {
		key := logoKeyFromURL(e.Record.Id, avatarURL)
		if key == "" {
			return
		}
		if err := h.cfg.Storage.Delete(key); err != nil {
			e.App.Logger().Warn("Failed to delete OAuth client logo from storage", "key", key, "error", err)
		}
	}
	app.OnRecordAfterUpdateSuccess(ClientsCollection).BindFunc(func(e *core.RecordEvent) error {
		previous := e.Record.Original()
		if avatar := previous.GetString("avatarUrl"); avatar != e.Record.GetString("avatarUrl") {
			deleteLogo(e, avatar)
		}
		// A soft delete is OAuthClient's destroy.
		if previous.GetString("deletedAt") == "" && e.Record.GetString("deletedAt") != "" {
			deleteLogo(e, e.Record.GetString("avatarUrl"))
		}
		return e.Next()
	})
	app.OnRecordAfterDeleteSuccess(ClientsCollection).BindFunc(func(e *core.RecordEvent) error {
		deleteLogo(e, e.Record.GetString("avatarUrl"))
		return e.Next()
	})
}

// revokeDynamicClients is RevokeDynamicOAuthClientsTask: it revokes the
// authorization codes and access tokens held by dynamically registered
// clients of a team, and by metadata document clients for users of the
// team, and returns how many it revoked.
func revokeDynamicClients(app core.App, teamID string) (int64, error) {
	// Metadata document clients are shared by all teams, so only the grants
	// held by users of this team are revoked.
	where := dbx.NewExp(
		"[[oauthClientId]] IN (SELECT [[id]] FROM {{"+ClientsCollection+"}} WHERE [[teamId]] = {:team} AND [[createdById]] = '') OR "+
			"([[oauthClientId]] IN (SELECT [[id]] FROM {{"+ClientsCollection+"}} WHERE [[teamId]] = '') AND "+
			"[[userId]] IN (SELECT [[id]] FROM {{users}} WHERE [[teamId]] = {:team}))",
		dbx.Params{"team": teamID})
	var count int64
	err := app.RunInTransaction(func(tx core.App) error {
		authentications, err := revokeGrants(tx, where)
		if err != nil {
			return err
		}
		res, err := tx.NonconcurrentDB().Delete(CodesCollection, where).Execute()
		if err != nil {
			return err
		}
		codes, err := res.RowsAffected()
		count = authentications + codes
		return err
	})
	return count, err
}

// mcpTurnedOff reports whether a teams.update event turned the team's MCP
// preference off.
func mcpTurnedOff(ev events.Event) bool {
	if ev.Changes == nil {
		return false
	}
	// The preferences may be raw JSON or decoded, depending on whether the
	// event went through the job queue.
	raw, err := json.Marshal(ev.Changes.Attributes["preferences"])
	if err != nil {
		return false
	}
	var prefs map[string]any
	if json.Unmarshal(raw, &prefs) != nil {
		return false
	}
	off, ok := prefs["mcp"].(bool)
	return ok && !off
}

// registerLogoTask registers UploadOAuthClientLogoTask.
func (h *handlers) registerLogoTask(q *jobs.Queue) {
	jobs.Define(q, UploadLogoTask, jobs.TaskOptions{MaxAttempts: 2, Priority: jobs.PriorityBackground}, h.uploadLogo)
}

// registerMCPRevocation registers RevokeDynamicOAuthClientsTask and
// TeamUpdatedProcessor, which schedules it when a workspace turns MCP off.
func registerMCPRevocation(q *jobs.Queue) {
	jobs.Define(q, RevokeDynamicClientsTask, jobs.TaskOptions{},
		func(_ context.Context, app core.App, props struct {
			TeamID string `json:"teamId"`
		}) error {
			n, err := revokeDynamicClients(app, props.TeamID)
			if n > 0 {
				app.Logger().Info("Revoked grants held by dynamic OAuth clients", "teamId", props.TeamID, "count", n)
			}
			return err
		})

	// Dynamically registered clients exist only to serve MCP, so their
	// outstanding access is revoked when the workspace turns the feature
	// off.
	q.Processor("TeamUpdatedProcessor", []string{"teams.update"},
		func(_ context.Context, app core.App, ev events.Event) error {
			if !mcpTurnedOff(ev) {
				return nil
			}
			return q.EnqueueWith(app, RevokeDynamicClientsTask, map[string]string{"teamId": ev.TeamID},
				jobs.Options{Key: "revoke-dynamic-oauth-clients:" + ev.TeamID})
		})
}
