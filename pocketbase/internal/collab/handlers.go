package collab

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/documents"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
)

type handlers struct {
	cfg Config
}

type authenticateRequest struct {
	Token      string `json:"token"`
	DocumentID string `json:"documentId"`
	// Host is the hostname the connection came to, which must belong to the
	// token's workspace when cloud hosted.
	Host string `json:"host"`
}

// authenticate is AuthenticationExtension.onAuthenticate's lookup: it
// verifies the connection's session or collaboration token and what its user
// may do with the document. The sidecar checks the room name against the
// returned id and state generation.
func (h *handlers) authenticate(e *core.RequestEvent) error {
	var req authenticateRequest
	if err := e.BindBody(&req); err != nil || req.DocumentID == "" {
		return fail(e, http.StatusBadRequest, "validation_error", "token and documentId are required")
	}

	s, err := auth.UserForToken(e.App, h.cfg.Auth, req.Token, strings.ToLower(req.Host), auth.CollaborationScope)
	if err != nil {
		var authErr *auth.Error
		if errors.As(err, &authErr) {
			return fail(e, authErr.Status, authErr.ID, authErr.Error())
		}
		return err
	}

	doc, err := e.App.FindRecordById("documents", req.DocumentID)
	if errors.Is(err, sql.ErrNoRows) {
		return fail(e, http.StatusForbidden, "authorization_required", "Authorization required")
	}
	if err != nil {
		return err
	}
	access, err := h.cfg.Authorize(e.App, s.User, s.Team, doc)
	if err != nil {
		return err
	}
	if !access.Read {
		return fail(e, http.StatusForbidden, "authorization_required", "Authorization required")
	}

	// The connection counts as a session from here, as the proxy counted it
	// from the upgrade: the sidecar reports it only once the room's state has
	// loaded, and state must not be flattened in between.
	sessionsOf(e.App).open([]string{doc.Id}, time.Now())

	res := map[string]any{
		"user": map[string]any{
			"id":     s.User.Id,
			"name":   s.User.GetString("name"),
			"teamId": s.User.GetString("teamId"),
		},
		"documentId":      doc.Id,
		"stateGeneration": doc.GetInt("stateGeneration"),
		"readOnly":        !access.Update,
	}
	if !s.ExpiresAt.IsZero() {
		res["expiresAt"] = s.ExpiresAt.UTC().Format(time.RFC3339)
	}
	return e.JSON(http.StatusOK, res)
}

type documentRequest struct {
	DocumentID string `json:"documentId"`
}

// load returns what the sidecar builds a room from: the collaborative state
// when the document has one, otherwise its content, or its Markdown text for
// documents from before content existed, with the source fingerprint that
// initialize checks.
func (h *handlers) load(e *core.RequestEvent) error {
	var req documentRequest
	if err := e.BindBody(&req); err != nil || req.DocumentID == "" {
		return fail(e, http.StatusBadRequest, "validation_error", "documentId is required")
	}
	doc, err := e.App.FindRecordById("documents", req.DocumentID)
	if errors.Is(err, sql.ErrNoRows) {
		return fail(e, http.StatusNotFound, "not_found", "Document not found")
	}
	if err != nil {
		return err
	}
	res := map[string]any{
		"state":           doc.GetString("state"),
		"stateGeneration": doc.GetInt("stateGeneration"),
	}
	// A room is built from its state when there is one.
	if doc.GetString("state") == "" {
		res["content"] = present.JSON(doc, "content")
		res["text"] = doc.GetString("text")
		res["source"] = sourceOf(doc)
	}
	return e.JSON(http.StatusOK, res)
}

type initializeRequest struct {
	DocumentID      string `json:"documentId"`
	StateGeneration int    `json:"stateGeneration"`
	State           string `json:"state"`
	// Source is the fingerprint load returned with the content the state was
	// built from. The state is refused when the content changed since.
	Source string `json:"source"`
}

// initialize saves the first collaborative state of a document, built by the
// sidecar from its content, unless the document gained state or its content
// changed in the meantime. It answers with the state the document has now,
// which the room must use so that every client merges into the same history:
// initialized is false and state holds the other state when it lost, or is
// empty when the content changed and the state must be built again. Like
// PersistenceExtension it changes nothing else, so no hooks run and updatedAt
// stays.
func (h *handlers) initialize(e *core.RequestEvent) error {
	var req initializeRequest
	if err := e.BindBody(&req); err != nil || req.DocumentID == "" || req.State == "" {
		return fail(e, http.StatusBadRequest, "validation_error", "documentId and state are required")
	}
	if _, err := base64.StdEncoding.DecodeString(req.State); err != nil {
		return fail(e, http.StatusBadRequest, "validation_error", "state must be base64")
	}

	res := map[string]any{"initialized": false}
	err := e.App.RunInTransaction(func(tx core.App) error {
		// The read and the write share the transaction, so an update of the
		// content cannot land between them.
		doc, err := tx.FindRecordById("documents", req.DocumentID)
		if err != nil {
			return err
		}
		generation := doc.GetInt("stateGeneration")
		res["stateGeneration"] = generation
		if state := doc.GetString("state"); state != "" || generation != req.StateGeneration {
			res["state"] = state
			return nil
		}
		if req.Source != "" && req.Source != sourceOf(doc) {
			res["state"] = ""
			return nil
		}
		if _, err := tx.DB().Update("documents",
			dbx.Params{"state": req.State},
			dbx.HashExp{"id": doc.Id},
		).Execute(); err != nil {
			return err
		}
		res["initialized"] = true
		return nil
	})
	if errors.Is(err, sql.ErrNoRows) {
		return fail(e, http.StatusNotFound, "not_found", "Document not found")
	}
	if err != nil {
		return err
	}
	return e.JSON(http.StatusOK, res)
}

// sourceOf fingerprints what the first state of a document is built from: its
// content, or its Markdown text when it has none.
func sourceOf(doc *core.Record) string {
	sum := sha256.Sum256([]byte(doc.GetString("content") + "\x00" + doc.GetString("text")))
	return hex.EncodeToString(sum[:])
}

type storeRequest struct {
	DocumentID      string          `json:"documentId"`
	StateGeneration int             `json:"stateGeneration"`
	State           string          `json:"state"`
	Content         json.RawMessage `json:"content"`
	Text            *string         `json:"text"`
	// Flattened is set when the state was rebuilt without edit history
	// because it outgrew the maximum length. It starts a new generation.
	Flattened bool `json:"flattened"`
	// CollaboratorIDs are the users who edited since the last save, in edit
	// order, with the last editor last.
	CollaboratorIDs []string `json:"collaboratorIds"`
	// PermanentUserIDs are the users the editor recorded in the state. They
	// become collaborators, but as clients write them they never decide the
	// last editor.
	PermanentUserIDs []string `json:"permanentUserIds"`
	EditorVersion    string   `json:"editorVersion"`
	// Done is set when the last connection to the document left.
	Done bool `json:"done"`
}

// store is documentCollaborativeUpdater: it saves a collaborative snapshot
// with its editors, unless the snapshot belongs to an earlier state
// generation, and schedules the documents.update event. reset tells the
// sidecar that connected clients must reconnect to the current generation.
func (h *handlers) store(e *core.RequestEvent) error {
	var req storeRequest
	if err := e.BindBody(&req); err != nil || req.DocumentID == "" || req.State == "" || len(req.Content) == 0 {
		return fail(e, http.StatusBadRequest, "validation_error", "documentId, state and content are required")
	}
	if _, err := base64.StdEncoding.DecodeString(req.State); err != nil {
		return fail(e, http.StatusBadRequest, "validation_error", "state must be base64")
	}
	if !json.Valid(req.Content) {
		return fail(e, http.StatusBadRequest, "validation_error", "content must be JSON")
	}

	// The save skips the Document hooks, which would build missing content
	// from the text, so the content must be a document.
	if c := bytes.TrimSpace(req.Content); len(c) == 0 || c[0] != '{' {
		return fail(e, http.StatusBadRequest, "validation_error", "content must be a JSON object")
	}

	reset := false
	err := e.App.RunInTransaction(func(tx core.App) error {
		doc, err := tx.FindRecordById("documents", req.DocumentID)
		if err != nil {
			return err
		}

		// The state of an earlier generation must not overwrite the current state.
		if doc.GetInt("stateGeneration") != req.StateGeneration {
			tx.Logger().Info("Not persisting document, state generation is not current",
				"documentId", doc.Id, "stateGeneration", req.StateGeneration)
			reset = true
			return nil
		}

		current, _ := present.JSON(doc, "content").(json.RawMessage)
		if content.Equal(current, req.Content) {
			return nil
		}

		lastModifiedByID := doc.GetString("lastModifiedById")
		if doc.GetDateTime("deletedAt").IsZero() && len(req.CollaboratorIDs) > 0 {
			lastModifiedByID = req.CollaboratorIDs[len(req.CollaboratorIDs)-1]
		}

		var collaboratorIDs []string
		_ = doc.UnmarshalJSONField("collaboratorIds", &collaboratorIDs)
		ids := append([]string{lastModifiedByID}, req.CollaboratorIDs...)
		for _, id := range append(ids, req.PermanentUserIDs...) {
			if id != "" && !slices.Contains(collaboratorIDs, id) {
				collaboratorIDs = append(collaboratorIDs, id)
			}
		}

		// Stored as an empty list rather than null, as the Document hooks
		// would, since they do not run on this save.
		if collaboratorIDs == nil {
			collaboratorIDs = []string{}
		}

		generation := doc.GetInt("stateGeneration")
		if req.Flattened {
			generation++
			reset = true
		}

		doc.Set("content", types.JSONRaw(req.Content))
		doc.Set("state", req.State)
		doc.Set("stateGeneration", generation)
		doc.Set("lastModifiedById", lastModifiedByID)
		doc.Set("collaboratorIds", collaboratorIDs)
		doc.Set("editorVersion", newerVersion(doc.GetString("editorVersion"), req.EditorVersion))
		doc.Set("revisionCount", doc.GetInt("revisionCount")+1)
		if req.Text != nil {
			// Keeps the search index, which is built from text, current.
			doc.Set("text", *req.Text)
		}

		// Like hooks: false in Node, this write skips the Document hooks,
		// which would count the revision a second time, and is not audited
		// as a record change. The collaborative update event follows it
		// instead.
		ctx := documents.WithoutHooks(reqctx.WithoutEvent(e.Request.Context()))
		if err := tx.WithContext(ctx).SaveNoValidate(doc); err != nil {
			return err
		}

		// The next revision is attributed to the editors up to this save.
		// Attribution only credits editors, so failing to record it must not
		// prevent the document itself from being saved, as in Node. Without a
		// sequence the revision consumes no pending attribution.
		sequence, err := TrackCollaborators(tx, doc.Id, req.CollaboratorIDs)
		if err != nil {
			tx.Logger().Warn("Unable to track the collaborators of a document", "documentId", doc.Id, "error", err)
			sequence = 0
		}
		data := map[string]any{
			"multiplayer": true,
			"title":       doc.GetString("title"),
			"done":        req.Done,
		}
		if sequence > 0 {
			data["collaborators"] = sequence
		}

		ctx = reqctx.WithActor(context.WithoutCancel(e.Request.Context()), reqctx.Actor{
			UserID:   lastModifiedByID,
			TeamID:   doc.GetString("teamId"),
			AuthType: "app",
		})
		ctx = reqctx.WithEvent(ctx, reqctx.EventOptions{
			Name: "update",
			Data: data,
			// Event.schedule publishes without writing the event.
			SkipPersist: true,
		})
		return events.Record(ctx, tx, h.cfg.Publisher, doc, "update", nil)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return fail(e, http.StatusNotFound, "not_found", "Document not found")
	}
	if err != nil {
		return err
	}
	return e.JSON(http.StatusOK, map[string]any{"reset": reset})
}

type viewRequest struct {
	DocumentID string `json:"documentId"`
	UserID     string `json:"userId"`
}

// view is ViewsExtension.onChange: it marks the user as editing the document
// (View.touch) and as active (User.updateActiveAt, at most every 5 minutes).
func (h *handlers) view(e *core.RequestEvent) error {
	var req viewRequest
	if err := e.BindBody(&req); err != nil || req.DocumentID == "" || req.UserID == "" {
		return fail(e, http.StatusBadRequest, "validation_error", "documentId and userId are required")
	}
	now := types.NowDateTime().String()
	fiveMinutesAgo := types.NowDateTime().Add(-5 * time.Minute).String()

	err := e.App.RunInTransaction(func(tx core.App) error {
		if _, err := tx.DB().Update("views",
			dbx.Params{"updatedAt": now, "lastEditingAt": now},
			dbx.HashExp{"documentId": req.DocumentID, "userId": req.UserID},
		).Execute(); err != nil {
			return err
		}
		_, err := tx.DB().Update("users",
			dbx.Params{"lastActiveAt": now},
			dbx.And(dbx.HashExp{"id": req.UserID}, dbx.NewExp("[[lastActiveAt]] = '' OR [[lastActiveAt]] < {:since}", dbx.Params{"since": fiveMinutesAgo})),
		).Execute()
		return err
	})
	if err != nil {
		return err
	}
	return e.JSON(http.StatusOK, map[string]any{"ok": true})
}

// newerVersion returns the greater of two editor versions (x.y.z), either of
// which may be empty, as documentCollaborativeUpdater does with semver.gt.
func newerVersion(a, b string) string {
	if a == "" || b == "" {
		return a + b
	}
	if compareVersions(b, a) > 0 {
		return b
	}
	return a
}

// compareVersions compares two x.y.z versions like semver: a version
// without a pre-release is greater than the same version with one.
func compareVersions(a, b string) int {
	a, preA, _ := strings.Cut(strings.SplitN(a, "+", 2)[0], "-")
	b, preB, _ := strings.Cut(strings.SplitN(b, "+", 2)[0], "-")
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(pa) || i < len(pb); i++ {
		var x, y int
		if i < len(pa) {
			x, _ = strconv.Atoi(pa[i])
		}
		if i < len(pb) {
			y, _ = strconv.Atoi(pb[i])
		}
		if x != y {
			if x > y {
				return 1
			}
			return -1
		}
	}
	switch {
	case preA == preB:
		return 0
	case preA == "":
		return 1
	case preB == "":
		return -1
	}
	return strings.Compare(preA, preB)
}

// discard is the Publisher used when none is configured.
type discard struct{}

func (discard) Publish(core.App, events.Event) error { return nil }
