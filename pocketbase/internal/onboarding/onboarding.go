// Package onboarding creates a new workspace's "Welcome" collection and its
// guide documents, as provisionFirstCollection in
// server/commands/accountProvisioner.ts does after a sign-in that creates a
// workspace or its first user (auth.Result.Welcome).
//
// The collection and documents are made through the collections.create and
// documents.create routes, as the signed-in user, so they get the routes'
// memberships, structure, events and search index. The documents' markdown
// is server/onboarding/<title>.md in the web app's files (WEB_ROOT), stored
// as written (documents.WithTextAsSent): Node saves the guides with
// Document.createWithCtx, without the route's text preprocessing.
package onboarding

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/documents"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

// Titles are the guide documents, in the order Node creates them. Each is
// published at the top of the collection, so the last comes first.
var Titles = []string{"Integrations & API", "Our Editor", "Getting Started", "What is Outline"}

// Config configures the onboarding collection.
type Config struct {
	// AppName is named in the collection's description (APP_NAME, by
	// default Outline).
	AppName string

	// Root holds server/onboarding.
	Root string
}

// Register returns the auth.Config.Welcome function, which calls the API
// routes the app serves.
func Register(app core.App, cfg Config) func(e *core.RequestEvent, sessionToken string) error {
	var mux func() (http.Handler, error)
	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		mux = sync.OnceValues(se.Router.BuildMux)
		return se.Next()
	})
	return func(e *core.RequestEvent, sessionToken string) error {
		if mux == nil {
			return fmt.Errorf("onboarding: the API routes are not served")
		}
		m, err := mux()
		if err != nil {
			return err
		}
		return welcome(e, cfg, m, sessionToken)
	}
}

// welcome creates the collection and its documents through the API routes of
// mux, as the session of sessionToken.
func welcome(e *core.RequestEvent, cfg Config, mux http.Handler, sessionToken string) error {
	caller := func(method string, body map[string]any) (string, error) {
		return call(e.Request, mux, sessionToken, method, body)
	}

	// Read every guide first, so a missing file creates nothing.
	texts := make([]string, len(Titles))
	for i, title := range Titles {
		b, err := os.ReadFile(filepath.Join(cfg.Root, "server", "onboarding", title+".md"))
		if err != nil {
			return err
		}
		texts[i] = string(b)
	}

	collectionID, err := caller("collections.create", map[string]any{
		"name":        "Welcome",
		"description": fmt.Sprintf("This collection is a quick guide to what %s is all about. Feel free to delete this collection once your team is up to speed with the basics!", cmp.Or(cfg.AppName, "Outline")),
		"permission":  "read_write",
	})
	if err != nil {
		return err
	}
	var ids []any
	for i, title := range Titles {
		id, err := caller("documents.create", map[string]any{
			"title": title, "text": texts[i], "collectionId": collectionID, "publish": true,
		})
		if err != nil {
			// The guides created so far stay, so mark them too.
			return errors.Join(err, markWelcome(e.App, ids))
		}
		ids = append(ids, id)
	}
	return markWelcome(e.App, ids)
}

// markWelcome sets isWelcome on the guide documents of ids, which is not a
// field the API sets.
func markWelcome(app core.App, ids []any) error {
	if len(ids) == 0 {
		return nil
	}
	_, err := app.DB().Update("documents", dbx.Params{"isWelcome": true}, dbx.HashExp{"id": ids}).Execute()
	return err
}

// call runs an API method as the session of sessionToken and returns the id
// of the record in its data.
func call(parent *http.Request, mux http.Handler, sessionToken, method string, body map[string]any) (string, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return "", err
	}
	rec := service.Dispatch(parent, mux, method, b, func(r *http.Request) {
		// The sign-in's own request may carry another session's cookie.
		r.Header.Del("Cookie")
		r.Header.Set("Authorization", "Bearer "+sessionToken)

		// Only the id is read: API version 3 presents the stored content as
		// is, without converting it to markdown in the sidecar after the
		// record is saved, where a failure would hide a created record.
		r.Header.Set("x-api-version", "3")

		// The guides are stored as written, as Node creates them without
		// the documents.create route.
		*r = *r.WithContext(documents.WithTextAsSent(r.Context()))
	})
	var res struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &res)
	if rec.Code != http.StatusOK || res.Data.ID == "" {
		return "", fmt.Errorf("%s: %d %s", method, rec.Code, res.Message)
	}
	return res.Data.ID, nil
}
