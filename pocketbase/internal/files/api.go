package files

import (
	"errors"
	"fmt"
	"mime"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/apis"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/router"
	"github.com/pocketbase/pocketbase/tools/types"
)

const attachmentsCollection = "attachments"

// apiError is an error in Outline's API error format.
type apiError struct {
	status int
	id     string
	msg    string
}

func (e *apiError) Error() string { return e.msg }

func validationError(format string, args ...any) error {
	return &apiError{http.StatusBadRequest, "validation_error", fmt.Sprintf(format, args...)}
}

func invalidRequestError(msg string) error {
	return &apiError{http.StatusBadRequest, "invalid_request", msg}
}

func authenticationError(msg string) error {
	return &apiError{http.StatusUnauthorized, "authentication_required", msg}
}

func authorizationError() error {
	return &apiError{http.StatusForbidden, "authorization_error", "Authorization error"}
}

func notFoundError() error {
	return &apiError{http.StatusNotFound, "not_found", "Resource not found"}
}

// api serves Outline's attachments.* and files.* RPC endpoints.
type api struct {
	app     core.App
	cfg     Config
	storage *Storage
}

func (a *api) bind(r *router.Router[*core.RequestEvent]) {
	g := r.Group("/api")
	g.POST("/attachments.list", a.handle(a.list))
	g.POST("/attachments.create", a.handle(a.create))
	g.POST("/attachments.delete", a.handle(a.delete))
	g.GET("/attachments.redirect", a.handle(a.redirect))
	g.POST("/attachments.redirect", a.handle(a.redirect))
	g.GET("/files.get", a.handle(a.get))
	// Uploads up to the largest preset limit, plus room for the form fields.
	g.POST("/files.create", a.handle(a.upload)).Bind(apis.BodyLimit(a.cfg.maxFileSize() + 1<<20))
}

// handle adapts a handler to Outline's response envelope: successful JSON
// bodies get "status" and "ok", errors become {ok, error, status, message}.
func (a *api) handle(fn func(e *core.RequestEvent) (any, error)) func(e *core.RequestEvent) error {
	return func(e *core.RequestEvent) error {
		body, err := fn(e)
		if err != nil {
			var ae *apiError
			if !errors.As(err, &ae) {
				var re *router.ApiError
				if errors.As(err, &re) {
					ae = &apiError{re.Status, "error", re.Message}
				} else {
					e.App.Logger().Error("Outline files API error", "path", e.Request.URL.Path, "error", err)
					ae = &apiError{http.StatusInternalServerError, "internal_server_error", "Internal error"}
				}
			}
			return e.JSON(ae.status, map[string]any{
				"ok": false, "error": ae.id, "status": ae.status, "message": ae.msg,
			})
		}
		if body == nil {
			return nil // the handler wrote the response itself
		}
		m := body.(map[string]any)
		m["status"] = http.StatusOK
		m["ok"] = true
		return e.JSON(http.StatusOK, m)
	}
}

func (a *api) actor(e *core.RequestEvent) (*Actor, error) {
	return a.cfg.ResolveActor(e)
}

func (a *api) requireActor(e *core.RequestEvent) (*Actor, error) {
	actor, err := a.actor(e)
	if err != nil {
		return nil, err
	}
	if actor == nil {
		return nil, authenticationError("Authentication required")
	}
	return actor, nil
}

func (a *api) authorizeDocument(actor *Actor, documentID string) error {
	ok, err := a.cfg.CanUpdateDocument(a.app, actor, documentID)
	if err != nil {
		return err
	}
	if !ok {
		return authorizationError()
	}
	return nil
}

func (a *api) findAttachment(id string) (*core.Record, error) {
	if uuid.Validate(id) != nil {
		return nil, validationError("id: must be a valid uuid")
	}
	rec, err := a.app.FindRecordById(attachmentsCollection, id)
	if err != nil {
		return nil, notFoundError()
	}
	return rec, nil
}

func (a *api) findAttachmentByKey(key string) (*core.Record, error) {
	rec, err := a.app.FindFirstRecordByData(attachmentsCollection, "key", key)
	if err != nil {
		return nil, nil
	}
	return rec, nil
}

// --- attachments.list ------------------------------------------------------

func (a *api) list(e *core.RequestEvent) (any, error) {
	actor, err := a.requireActor(e)
	if err != nil {
		return nil, err
	}
	var body struct {
		DocumentID string `json:"documentId" form:"documentId"`
		UserID     string `json:"userId" form:"userId"`
		Offset     int    `json:"offset" form:"offset"`
		Limit      int    `json:"limit" form:"limit"`
	}
	if err := e.BindBody(&body); err != nil {
		return nil, validationError("invalid request body")
	}
	if body.Limit <= 0 {
		body.Limit = 25
	}
	if body.Limit > 100 {
		return nil, validationError("limit: must be 100 or less")
	}
	if body.Offset < 0 {
		return nil, validationError("offset: must be 0 or more")
	}

	where := dbx.HashExp{"teamId": actor.TeamID, "userId": actor.ID}
	if body.UserID != "" && actor.IsAdmin {
		where["userId"] = body.UserID
	}
	if body.DocumentID != "" {
		if err := a.authorizeDocument(actor, body.DocumentID); err != nil {
			return nil, err
		}
		where["documentId"] = body.DocumentID
	}

	var found []*core.Record
	q := a.app.RecordQuery(attachmentsCollection).AndWhere(where).OrderBy("createdAt DESC").
		Offset(int64(body.Offset)).Limit(int64(body.Limit))
	if err := q.All(&found); err != nil {
		return nil, err
	}
	var total int
	if err := a.app.RecordQuery(attachmentsCollection).Select("count(*)").AndWhere(where).Row(&total); err != nil {
		return nil, err
	}

	data := make([]map[string]any, len(found))
	policies := make([]map[string]any, len(found))
	for i, r := range found {
		data[i] = a.present(r)
		can := canManageAttachment(actor, r)
		policies[i] = map[string]any{
			"id":        r.Id,
			"abilities": map[string]bool{"read": can, "update": can, "delete": can},
		}
	}
	return map[string]any{
		"pagination": map[string]any{"offset": body.Offset, "limit": body.Limit, "total": total},
		"data":       data,
		"policies":   policies,
	}, nil
}

// --- attachments.create ----------------------------------------------------

func (a *api) create(e *core.RequestEvent) (any, error) {
	actor, err := a.requireActor(e)
	if err != nil {
		return nil, err
	}
	var body struct {
		ID          string  `json:"id" form:"id"`
		Name        *string `json:"name" form:"name"`
		DocumentID  string  `json:"documentId" form:"documentId"`
		ContentType string  `json:"contentType" form:"contentType"`
		Size        *int64  `json:"size" form:"size"`
		Preset      Preset  `json:"preset" form:"preset"`
	}
	if err := e.BindBody(&body); err != nil {
		return nil, validationError("invalid request body")
	}
	if body.Name == nil {
		return nil, validationError("name: Required")
	}
	if body.Size == nil || *body.Size < 0 {
		return nil, validationError("size: must be a non-negative integer")
	}
	if body.ID != "" && uuid.Validate(body.ID) != nil {
		return nil, validationError("id: must be a valid uuid")
	}
	if body.DocumentID != "" && uuid.Validate(body.DocumentID) != nil {
		return nil, validationError("documentId: must be a valid uuid")
	}
	if body.ContentType == "" {
		body.ContentType = "application/octet-stream"
	}
	if body.Preset == "" {
		body.Preset = PresetDocumentAttachment
	}
	if !slices.Contains(presets, body.Preset) {
		return nil, validationError("preset: invalid value")
	}

	if body.DocumentID != "" {
		if err := a.authorizeDocument(actor, body.DocumentID); err != nil {
			return nil, err
		}
	}

	// All user types can upload an avatar, so no further authorization is
	// needed for them. Imports into a workspace need an admin.
	switch body.Preset {
	case PresetAvatar:
		if !slices.Contains(avatarContentTypes, body.ContentType) {
			return nil, validationError("contentType must be one of %s", strings.Join(avatarContentTypes, ", "))
		}
	case PresetWorkspaceImport:
		if !actor.IsAdmin {
			return nil, authorizationError()
		}
	case PresetEmoji:
		if !slices.Contains(emojiContentTypes, body.ContentType) {
			return nil, validationError("contentType must be one of %s", strings.Join(emojiContentTypes, ", "))
		}
	}

	maxUploadSize := a.cfg.MaxUploadSize(body.Preset)
	if *body.Size > maxUploadSize {
		return nil, validationError("Sorry, this file is too large – the maximum size is %s", humanBytes(maxUploadSize))
	}
	if a.cfg.UploadMethod == "put" {
		return nil, invalidRequestError(`The current storage backend does not support PUT uploads. Set AWS_S3_UPLOAD_METHOD to "post" or use an S3-compatible storage provider.`)
	}

	id := body.ID
	if id == "" {
		id = uuid.NewString()
	}
	key := AttachmentKey(id, *body.Name, actor.ID)
	acl := a.cfg.ACL(body.Preset)

	collection, err := a.app.FindCachedCollectionByNameOrId(attachmentsCollection)
	if err != nil {
		return nil, err
	}
	rec := core.NewRecord(collection)
	rec.Id = id
	rec.Set("key", key)
	rec.Set("acl", acl)
	rec.Set("size", *body.Size)
	rec.Set("contentType", body.ContentType)
	rec.Set("documentId", body.DocumentID)
	rec.Set("teamId", actor.TeamID)
	rec.Set("userId", actor.ID)
	if exp := Expiry(body.Preset, time.Now()); !exp.IsZero() {
		rec.Set("expiresAt", exp)
	}
	if err := a.app.Save(rec); err != nil {
		if _, findErr := a.app.FindRecordById(attachmentsCollection, id); findErr == nil {
			return nil, validationError("An attachment with this id already exists")
		}
		return nil, err
	}

	sig, err := a.cfg.SignUpload(key)
	if err != nil {
		return nil, err
	}

	attachment := a.present(rec)
	attachment["url"] = redirectURL(id)

	return map[string]any{
		"data": map[string]any{
			"mode":      "post",
			"uploadUrl": "/api/files.create",
			"form": map[string]any{
				"Cache-Control": "max-age=31557600",
				"Content-Type":  body.ContentType,
				"key":           key,
				"acl":           acl,
				"maxUploadSize": strconv.FormatInt(maxUploadSize, 10),
				"contentType":   body.ContentType,
				"sig":           sig,
			},
			"attachment": attachment,
		},
	}, nil
}

// --- attachments.delete ----------------------------------------------------

func (a *api) delete(e *core.RequestEvent) (any, error) {
	actor, err := a.requireActor(e)
	if err != nil {
		return nil, err
	}
	var body struct {
		ID string `json:"id" form:"id"`
	}
	if err := e.BindBody(&body); err != nil {
		return nil, validationError("invalid request body")
	}
	rec, err := a.findAttachment(body.ID)
	if err != nil {
		return nil, err
	}
	if docID := rec.GetString("documentId"); docID != "" {
		if err := a.authorizeDocument(actor, docID); err != nil {
			return nil, err
		}
	}
	if !canManageAttachment(actor, rec) {
		return nil, authorizationError()
	}
	// The stored file is removed by the record delete hook.
	if err := a.app.Delete(rec); err != nil {
		return nil, err
	}
	return map[string]any{"success": true}, nil
}

// --- attachments.redirect --------------------------------------------------

func (a *api) redirect(e *core.RequestEvent) (any, error) {
	var body struct {
		ID string `json:"id" form:"id"`
	}
	if err := e.BindBody(&body); err != nil {
		return nil, validationError("invalid request body")
	}
	id := body.ID
	if id == "" {
		id = e.Request.URL.Query().Get("id")
	}
	if id == "" {
		return nil, validationError("id is required")
	}
	rec, err := a.findAttachment(id)
	if err != nil {
		return nil, err
	}
	actor, err := a.actor(e)
	if err != nil {
		return nil, err
	}

	// Private attachments are readable by any member of their workspace:
	// attachments belong to the workspace, not to a document.
	if isPrivate(rec) && (actor == nil || actor.TeamID != rec.GetString("teamId")) {
		return nil, authorizationError()
	}

	if err := a.touch(rec); err != nil {
		e.App.Logger().Warn("Failed to update attachment lastAccessedAt", "id", rec.Id, "error", err)
	}

	key := rec.GetString("key")
	if ParseKey(key).IsPublicBucket {
		e.Response.Header().Set("Cache-Control", "max-age=604800, immutable")
		return nil, e.Redirect(http.StatusFound, URLForKey(key))
	}
	url, err := a.cfg.SignedURL(key, DefaultSignedURLExpires)
	if err != nil {
		return nil, err
	}
	e.Response.Header().Set("Cache-Control",
		fmt.Sprintf("max-age=%d, immutable", int(SignedURLMinimumLifetime(DefaultSignedURLExpires).Seconds())))
	return nil, e.Redirect(http.StatusFound, url)
}

// touch records an access at most every five minutes, like
// Attachment.updateAccessedAt.
func (a *api) touch(rec *core.Record) error {
	last := rec.GetDateTime("lastAccessedAt")
	if !last.IsZero() && time.Since(last.Time()) < 5*time.Minute {
		return nil
	}
	_, err := a.app.DB().Update(attachmentsCollection,
		dbx.Params{"lastAccessedAt": types.NowDateTime().String()},
		dbx.HashExp{"id": rec.Id}).Execute()
	return err
}

// --- files.create ----------------------------------------------------------

func (a *api) upload(e *core.RequestEvent) (any, error) {
	if err := e.Request.ParseMultipartForm(router.DefaultMaxMemory); err != nil {
		return nil, validationError("Request must be multipart/form-data")
	}
	key := e.Request.FormValue("key")
	sig := e.Request.FormValue("sig")
	if key == "" {
		return nil, validationError("key: Required")
	}
	if e.Request.MultipartForm == nil || len(e.Request.MultipartForm.File["file"]) == 0 {
		return nil, validationError("Request must include a file parameter")
	}
	fh := e.Request.MultipartForm.File["file"][0]

	// A short-lived signature authorizes the upload to this key without a
	// session.
	var actor *Actor
	if sig != "" {
		if err := a.cfg.VerifyUpload(sig, key); err != nil {
			return nil, authenticationError("Invalid signature")
		}
	} else {
		var err error
		if actor, err = a.requireActor(e); err != nil {
			return nil, err
		}
	}

	rec, err := a.findAttachmentByKey(key)
	if err != nil {
		return nil, err
	}
	if rec == nil {
		return nil, notFoundError()
	}
	if actor != nil && rec.GetString("userId") != actor.ID {
		return nil, authorizationError()
	}

	// Reject repeated uploads before the error paths below can destroy the
	// stored file.
	exists, err := a.storage.Exists(key)
	if err != nil {
		return nil, err
	}
	if exists {
		return nil, validationError("File already exists at %s", key)
	}

	declared := int64(rec.GetInt("size"))
	if fh.Size > declared {
		_ = a.app.Delete(rec)
		return nil, validationError("The uploaded file exceeds the declared size of %s", humanBytes(declared))
	}

	if err := a.storage.StoreMultipart(key, fh); err != nil {
		_ = a.app.Delete(rec)
		return nil, err
	}

	if fh.Size != declared {
		rec.Set("size", fh.Size)
		if err := a.app.UnsafeWithoutHooks().Save(rec); err != nil {
			return nil, err
		}
	}
	return map[string]any{"success": true}, nil
}

// --- files.get -------------------------------------------------------------

func (a *api) get(e *core.RequestEvent) (any, error) {
	q := e.Request.URL.Query()
	sig := q.Get("sig")
	key := q.Get("key")

	if sig != "" {
		signed, err := a.cfg.VerifyDownload(sig)
		if err != nil {
			return nil, authenticationError("Invalid signature")
		}
		key = signed
	} else if key == "" {
		return nil, validationError("Must provide either key or sig parameter")
	}
	if !validKey(key) {
		return nil, validationError("Invalid file key %s", key)
	}

	parsed := ParseKey(key)
	rec, err := a.findAttachmentByKey(key)
	if err != nil {
		return nil, err
	}

	// Public buckets, signed requests and public-read attachments need no
	// session.
	if !(parsed.IsPublicBucket || sig != "" || (rec != nil && !isPrivate(rec))) {
		if rec == nil {
			return nil, notFoundError()
		}
		actor, err := a.actor(e)
		if err != nil {
			return nil, err
		}
		if !canManageAttachment(actor, rec) {
			if actor == nil {
				return nil, authenticationError("Authentication required")
			}
			return nil, authorizationError()
		}
	}

	exists, err := a.storage.Exists(key)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, notFoundError()
	}

	fileName := parsed.FileName
	if fileName == "" {
		fileName = path.Base(key)
	}
	contentType := ""
	if rec != nil {
		contentType = rec.GetString("contentType")
	}
	if contentType == "" {
		contentType = mime.TypeByExtension(path.Ext(fileName))
	}
	if contentType == "" {
		contentType = "application/octet-stream"
	}

	disposition := contentDispositionType(contentType)
	if q.Get("download") != "" {
		disposition = "attachment"
	}

	h := e.Response.Header()
	if contentType == "application/pdf" {
		h.Del("X-Frame-Options")
		// Safari will not render PDFs in an embed with the sandbox directive.
		h.Set("Content-Security-Policy", "default-src 'self'; object-src 'self'; base-uri 'none';")
	} else {
		h.Set("Content-Security-Policy", "sandbox")
	}
	h.Set("Accept-Ranges", "bytes")
	h.Set("Access-Control-Allow-Origin", "*")
	h.Set("Cache-Control", "max-age=604800, immutable")
	h.Set("Content-Type", contentType)
	h.Set("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": fileName}))

	return nil, a.storage.Serve(e.Response, e.Request, key, fileName)
}

// --- helpers ---------------------------------------------------------------

func isPrivate(rec *core.Record) bool {
	return rec.GetString("acl") == "private"
}

func redirectURL(id string) string {
	return "/api/attachments.redirect?id=" + id
}

// present mirrors presenters/attachment.ts.
func (a *api) present(rec *core.Record) map[string]any {
	key := rec.GetString("key")
	url := redirectURL(rec.Id)
	if !isPrivate(rec) {
		url = URLForKey(key)
	}
	var documentID any
	if d := rec.GetString("documentId"); d != "" {
		documentID = d
	}
	return map[string]any{
		"id":          rec.Id,
		"userId":      rec.GetString("userId"),
		"documentId":  documentID,
		"contentType": rec.GetString("contentType"),
		"name":        path.Base(key),
		"url":         url,
		"size":        rec.GetInt("size"),
	}
}

// humanBytes formats a size like bytesToHumanReadable in shared/utils/files
// does on the server (binary units).
func humanBytes(n int64) string {
	units := []string{"Bytes", "KB", "MB", "GB", "TB"}
	f := float64(n)
	i := 0
	for f >= 1024 && i < len(units)-1 {
		f /= 1024
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%d %s", n, units[0])
	}
	return strings.TrimSuffix(strings.TrimRight(strconv.FormatFloat(f, 'f', 2, 64), "0"), ".") + " " + units[i]
}
