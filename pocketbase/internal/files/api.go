package files

import (
	"cmp"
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
	"github.com/pocketbase/pocketbase/tools/filesystem"
	"github.com/pocketbase/pocketbase/tools/router"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

const (
	attachmentsCollection = "attachments"
	// uploadTimeout is how long files.create may take to receive an upload,
	// as in the Node server.
	uploadTimeout = 30 * time.Minute
)

// presetContentTypes restricts the content types of some presets.
var presetContentTypes = map[Preset][]string{
	PresetAvatar: avatarContentTypes,
	PresetEmoji:  emojiContentTypes,
}

// handlers serves Outline's attachments.* and files.* RPC endpoints.
type handlers struct {
	app     core.App
	cfg     Config
	storage *Storage
}

func (h *handlers) bind(r *router.Router[*core.RequestEvent]) {
	g := r.Group("/api").Bind(api.Envelope(), auth.OptionalUser(h.cfg.Auth))
	csrf := api.RequireCSRFToken(h.cfg.SecretKey, auth.SessionCookie)
	g.POST("/attachments.list", h.list)
	// 25 requests per minute per user or IP address, as in the Node server.
	g.POST("/attachments.create", h.create).Bind(csrf, api.RateLimit(25, time.Minute, h.rateLimitKey))
	g.POST("/attachments.createFromUrl", h.createFromURL).Bind(csrf, api.RateLimit(25, time.Minute, h.rateLimitKey))
	g.POST("/attachments.delete", h.delete).Bind(csrf)
	g.GET("/attachments.redirect", h.redirect)
	g.POST("/attachments.redirect", h.redirect)
	// Signed downloads are authorized by their signature alone, so the
	// request's credentials are ignored, as in the Node server.
	g.GET("/files.get", h.get).Bind(auth.OptionalUserUnless(h.cfg.Auth, func(e *core.RequestEvent) bool {
		return e.Request.URL.Query().Get("sig") != ""
	}))
	// Uploads up to the largest preset limit, plus room for the form fields.
	// Session uploads check the CSRF token in the handler: signed uploads are
	// authorized by their signature, not the cookie.
	g.POST("/files.create", h.upload).Bind(
		apis.BodyLimit(h.cfg.maxFileSize()+1<<20),
		api.RateLimit(25, time.Minute, h.rateLimitKey),
	)
}

// rateLimitKey identifies the caller for rate limits: the user when there is
// one, otherwise the IP address.
func (h *handlers) rateLimitKey(e *core.RequestEvent) string {
	if actor, err := h.cfg.ResolveActor(e); err == nil && actor != nil {
		return "user:" + actor.ID
	}
	return "ip:" + e.RealIP()
}

func (h *handlers) requireActor(e *core.RequestEvent) (*Actor, error) {
	actor, err := h.cfg.ResolveActor(e)
	if err != nil {
		return nil, err
	}
	if actor == nil {
		return nil, api.AuthenticationError("Authentication required")
	}
	return actor, nil
}

// authorizeDocument checks can for the document, answering with an
// authorization error when it is denied.
func (h *handlers) authorizeDocument(can DocumentAuthorizer, actor *Actor, documentID string) error {
	ok, err := can(h.app, actor, documentID)
	if err != nil {
		return err
	}
	if !ok {
		return api.AuthorizationError()
	}
	return nil
}

func (h *handlers) findAttachment(id string) (*core.Record, error) {
	id, ok := urls.CanonicalUUID(id)
	if !ok {
		return nil, api.ValidationError("id: must be a valid uuid")
	}
	rec, err := h.app.FindRecordById(attachmentsCollection, id)
	if err != nil {
		return nil, api.NotFoundError()
	}
	return rec, nil
}

// findAttachmentByKey returns the attachment stored at key, or nil.
func (h *handlers) findAttachmentByKey(key string) *core.Record {
	rec, _ := h.app.FindFirstRecordByData(attachmentsCollection, "key", key)
	return rec
}

// canonicalUUID canonicalizes the optional UUID field name in place.
func canonicalUUID(name string, v *string) error {
	if *v == "" {
		return nil
	}
	id, ok := urls.CanonicalUUID(*v)
	if !ok {
		return api.ValidationError("%s: must be a valid uuid", name)
	}
	*v = id
	return nil
}

// newAttachment is an attachment to create for actor.
type newAttachment struct {
	ID, Key, ContentType, DocumentID string
	Preset                           Preset
	Size                             int64
}

// saveAttachment saves a new attachment owned by actor, with the ACL and
// expiry of its preset.
func (h *handlers) saveAttachment(actor *Actor, a newAttachment) (*core.Record, error) {
	collection, err := h.app.FindCachedCollectionByNameOrId(attachmentsCollection)
	if err != nil {
		return nil, err
	}
	rec := core.NewRecord(collection)
	rec.Id = a.ID
	rec.Set("key", a.Key)
	rec.Set("acl", h.cfg.ACL(a.Preset))
	rec.Set("size", a.Size)
	rec.Set("contentType", a.ContentType)
	rec.Set("documentId", a.DocumentID)
	rec.Set("teamId", actor.TeamID)
	rec.Set("userId", actor.ID)
	if exp := Expiry(a.Preset, time.Now()); !exp.IsZero() {
		rec.Set("expiresAt", exp)
	}
	if err := h.app.Save(rec); err != nil {
		if _, findErr := h.app.FindRecordById(attachmentsCollection, a.ID); findErr == nil {
			return nil, api.ValidationError("An attachment with this id already exists")
		}
		return nil, err
	}
	return rec, nil
}

// --- attachments.list ------------------------------------------------------

func (h *handlers) list(e *core.RequestEvent) error {
	actor, err := h.requireActor(e)
	if err != nil {
		return err
	}
	var body struct {
		DocumentID string `json:"documentId" form:"documentId"`
		UserID     string `json:"userId" form:"userId"`
		Offset     int    `json:"offset" form:"offset"`
		Limit      int    `json:"limit" form:"limit"`
	}
	if err := e.BindBody(&body); err != nil {
		return api.ValidationError("invalid request body")
	}
	if body.Limit <= 0 {
		body.Limit = 25
	}
	if body.Limit > 100 {
		return api.ValidationError("limit: must be 100 or less")
	}
	if body.Offset < 0 {
		return api.ValidationError("offset: must be 0 or more")
	}
	if err := cmp.Or(canonicalUUID("userId", &body.UserID), canonicalUUID("documentId", &body.DocumentID)); err != nil {
		return err
	}

	where := dbx.HashExp{"teamId": actor.TeamID, "userId": actor.ID}
	if body.UserID != "" && actor.IsAdmin {
		where["userId"] = body.UserID
	}
	if body.DocumentID != "" {
		// Listing only needs to read the document, as in the Node server.
		if err := h.authorizeDocument(h.cfg.CanReadDocument, actor, body.DocumentID); err != nil {
			return err
		}
		where["documentId"] = body.DocumentID
	}

	var found []*core.Record
	q := h.app.RecordQuery(attachmentsCollection).AndWhere(where).OrderBy("createdAt DESC").
		Offset(int64(body.Offset)).Limit(int64(body.Limit))
	if err := q.All(&found); err != nil {
		return err
	}
	var total int
	if err := h.app.RecordQuery(attachmentsCollection).Select("count(*)").AndWhere(where).Row(&total); err != nil {
		return err
	}

	data := make([]map[string]any, len(found))
	policies := make([]map[string]any, len(found))
	for i, r := range found {
		data[i] = Present(r)
		can := canManageAttachment(actor, r)
		policies[i] = map[string]any{
			"id":        r.Id,
			"abilities": map[string]bool{"read": can, "update": can, "delete": can},
		}
	}
	return api.OK(e, map[string]any{
		"pagination": map[string]any{"offset": body.Offset, "limit": body.Limit, "total": total},
		"data":       data,
		"policies":   policies,
	})
}

// --- attachments.create ----------------------------------------------------

func (h *handlers) create(e *core.RequestEvent) error {
	actor, err := h.requireActor(e)
	if err != nil {
		return err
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
		return api.ValidationError("invalid request body")
	}
	if body.Name == nil {
		return api.ValidationError("name: Required")
	}
	if body.Size == nil || *body.Size < 0 {
		return api.ValidationError("size: must be a non-negative integer")
	}
	if err := cmp.Or(canonicalUUID("id", &body.ID), canonicalUUID("documentId", &body.DocumentID)); err != nil {
		return err
	}
	if body.ContentType == "" {
		body.ContentType = "application/octet-stream"
	}
	if body.Preset == "" {
		body.Preset = PresetDocumentAttachment
	}
	if !slices.Contains(presets, body.Preset) {
		return api.ValidationError("preset: invalid value")
	}

	if body.DocumentID != "" {
		if err := h.authorizeDocument(h.cfg.CanUpdateDocument, actor, body.DocumentID); err != nil {
			return err
		}
	}
	// Any user can upload an avatar or emoji; imports into a workspace need
	// an admin.
	if allowed, ok := presetContentTypes[body.Preset]; ok && !slices.Contains(allowed, body.ContentType) {
		return api.ValidationError("contentType must be one of %s", strings.Join(allowed, ", "))
	}
	if body.Preset == PresetWorkspaceImport && !actor.IsAdmin {
		return api.AuthorizationError()
	}

	maxUploadSize := h.cfg.MaxUploadSize(body.Preset)
	if *body.Size > maxUploadSize {
		return api.ValidationError("Sorry, this file is too large – the maximum size is %s", HumanBytes(maxUploadSize))
	}

	id := body.ID
	if id == "" {
		id = uuid.NewString()
	}
	key := AttachmentKey(id, *body.Name, actor.ID)

	// Sign before saving, so a missing SECRET_KEY leaves no attachment
	// without a way to upload its file.
	sig, err := h.cfg.SignUpload(key)
	if err != nil {
		return err
	}

	rec, err := h.saveAttachment(actor, newAttachment{
		ID: id, Key: key, Preset: body.Preset, Size: *body.Size,
		ContentType: body.ContentType, DocumentID: body.DocumentID,
	})
	if err != nil {
		return err
	}

	attachment := Present(rec)
	attachment["url"] = RedirectURL(id)

	return api.OK(e, map[string]any{
		"data": map[string]any{
			"mode":      "post",
			"uploadUrl": "/api/files.create",
			"form": map[string]any{
				"Cache-Control": "max-age=31557600",
				"Content-Type":  body.ContentType,
				"key":           key,
				"acl":           rec.GetString("acl"),
				"maxUploadSize": strconv.FormatInt(maxUploadSize, 10),
				"contentType":   body.ContentType,
				"sig":           sig,
			},
			"attachment": attachment,
		},
	})
}

// --- attachments.delete ----------------------------------------------------

func (h *handlers) delete(e *core.RequestEvent) error {
	actor, err := h.requireActor(e)
	if err != nil {
		return err
	}
	var body struct {
		ID string `json:"id" form:"id"`
	}
	if err := e.BindBody(&body); err != nil {
		return api.ValidationError("invalid request body")
	}
	rec, err := h.findAttachment(body.ID)
	if err != nil {
		return err
	}
	if docID := rec.GetString("documentId"); docID != "" {
		if err := h.authorizeDocument(h.cfg.CanUpdateDocument, actor, docID); err != nil {
			return err
		}
	}
	if !canManageAttachment(actor, rec) {
		return api.AuthorizationError()
	}
	// The stored file is removed by the record delete hook.
	if err := h.app.Delete(rec); err != nil {
		return err
	}
	return api.OK(e, map[string]any{"success": true})
}

// --- attachments.redirect --------------------------------------------------

func (h *handlers) redirect(e *core.RequestEvent) error {
	var body struct {
		ID string `json:"id" form:"id"`
	}
	if err := e.BindBody(&body); err != nil {
		return api.ValidationError("invalid request body")
	}
	id := body.ID
	if id == "" {
		id = e.Request.URL.Query().Get("id")
	}
	if id == "" {
		return api.ValidationError("id is required")
	}
	rec, err := h.findAttachment(id)
	if err != nil {
		return err
	}
	actor, err := h.cfg.ResolveActor(e)
	if err != nil {
		return err
	}

	// Private attachments are readable by any member of their workspace:
	// attachments belong to the workspace, not to a document.
	if isPrivate(rec) && (actor == nil || actor.TeamID != rec.GetString("teamId")) {
		return api.AuthorizationError()
	}

	if err := h.touch(rec); err != nil {
		e.App.Logger().Warn("Failed to update attachment lastAccessedAt", "id", rec.Id, "error", err)
	}

	key := rec.GetString("key")
	if isPublicBucket(key) {
		e.Response.Header().Set("Cache-Control", "max-age=604800, immutable")
		return e.Redirect(http.StatusFound, URLForKey(key))
	}
	url, err := h.cfg.SignedURL(key, DefaultSignedURLExpires)
	if err != nil {
		return err
	}
	e.Response.Header().Set("Cache-Control",
		fmt.Sprintf("max-age=%d, immutable", int(SignedURLMinimumLifetime(DefaultSignedURLExpires).Seconds())))
	return e.Redirect(http.StatusFound, url)
}

// touch records an access at most every five minutes, like
// Attachment.updateAccessedAt.
func (h *handlers) touch(rec *core.Record) error {
	last := rec.GetDateTime("lastAccessedAt")
	if !last.IsZero() && time.Since(last.Time()) < 5*time.Minute {
		return nil
	}
	_, err := h.app.DB().Update(attachmentsCollection,
		dbx.Params{"lastAccessedAt": types.NowDateTime().String()},
		dbx.HashExp{"id": rec.Id}).Execute()
	return err
}

// --- files.create ----------------------------------------------------------

func (h *handlers) upload(e *core.RequestEvent) error {
	// Large imports can take longer than PocketBase's five-minute server
	// timeouts; the Node server allows uploads 30 minutes. Not every
	// ResponseWriter supports deadlines (httptest), so errors are ignored.
	rc := http.NewResponseController(e.Response)
	deadline := time.Now().Add(uploadTimeout)
	_ = rc.SetReadDeadline(deadline)
	_ = rc.SetWriteDeadline(deadline)

	if err := e.Request.ParseMultipartForm(router.DefaultMaxMemory); err != nil {
		// A body without a Content-Length only hits the limit while reading.
		if errors.Is(err, apis.ErrRequestEntityTooLarge) {
			return apis.ErrRequestEntityTooLarge
		}
		return api.ValidationError("Request must be multipart/form-data")
	}
	key := e.Request.FormValue("key")
	sig := e.Request.FormValue("sig")
	if key == "" {
		return api.ValidationError("key: Required")
	}
	uploaded := e.Request.MultipartForm.File["file"]
	if len(uploaded) == 0 {
		return api.ValidationError("Request must include a file parameter")
	}
	fh := uploaded[0]

	// A short-lived signature authorizes the upload to this key without a
	// session.
	var actor *Actor
	if sig != "" {
		if err := h.cfg.VerifyUpload(sig, key); err != nil {
			return api.AuthenticationError("Invalid signature")
		}
	} else {
		var err error
		if actor, err = h.requireActor(e); err != nil {
			return err
		}
		if err := api.VerifyCSRFToken(e, h.cfg.SecretKey, auth.SessionCookie); err != nil {
			return err
		}
	}

	rec := h.findAttachmentByKey(key)
	if rec == nil {
		return api.NotFoundError()
	}
	if actor != nil && rec.GetString("userId") != actor.ID {
		return api.AuthorizationError()
	}

	// Reject repeated uploads before the error paths below can destroy the
	// stored file.
	exists, err := h.storage.Exists(key)
	if err != nil {
		return err
	}
	if exists {
		return api.ValidationError("File already exists at %s", key)
	}

	declared := int64(rec.GetInt("size"))
	if fh.Size > declared {
		_ = h.app.Delete(rec)
		return api.ValidationError("The uploaded file exceeds the declared size of %s", HumanBytes(declared))
	}

	if err := h.storage.StoreMultipart(key, fh); err != nil {
		_ = h.app.Delete(rec)
		return err
	}

	if fh.Size != declared {
		rec.Set("size", fh.Size)
		if err := h.app.UnsafeWithoutHooks().Save(rec); err != nil {
			return err
		}
	}
	return api.OK(e, map[string]any{"success": true})
}

// --- files.get -------------------------------------------------------------

func (h *handlers) get(e *core.RequestEvent) error {
	q := e.Request.URL.Query()
	sig := q.Get("sig")
	key := q.Get("key")

	if sig != "" {
		signed, err := h.cfg.VerifyDownload(sig)
		if err != nil {
			return api.AuthenticationError("Invalid signature")
		}
		key = signed
	} else if key == "" {
		return api.ValidationError("Must provide either key or sig parameter")
	}
	if !validKey(key) {
		return api.ValidationError("Invalid file key %s", key)
	}

	rec := h.findAttachmentByKey(key)

	// Public buckets, signed requests and public-read attachments need no
	// session.
	needsSession := !isPublicBucket(key) && sig == "" && (rec == nil || isPrivate(rec))
	if needsSession {
		if rec == nil {
			return api.NotFoundError()
		}
		actor, err := h.cfg.ResolveActor(e)
		if err != nil {
			return err
		}
		if actor == nil {
			return api.AuthenticationError("Authentication required")
		}
		if !canManageAttachment(actor, rec) {
			return api.AuthorizationError()
		}
	}

	fileName := path.Base(key)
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

	hdr := e.Response.Header()
	if contentType == "application/pdf" {
		hdr.Del("X-Frame-Options")
		// Safari will not render PDFs in an embed with the sandbox directive.
		hdr.Set("Content-Security-Policy", "default-src 'self'; object-src 'self'; base-uri 'none';")
	} else {
		hdr.Set("Content-Security-Policy", "sandbox")
	}
	hdr.Set("Access-Control-Allow-Origin", "*")
	hdr.Set("Cache-Control", "max-age=604800, immutable")
	hdr.Set("Content-Type", contentType)
	hdr.Set("Content-Disposition", ContentDisposition(disposition, fileName))

	// Serve opens the file before writing anything, so a missing file or a
	// storage error can still be answered without the file's headers, which
	// would otherwise cache the error as immutable under the file's type.
	err := h.storage.Serve(e.Response, e.Request, key, fileName)
	if err == nil || e.Written() {
		return err
	}
	for _, name := range []string{"Cache-Control", "Content-Type", "Content-Disposition", "Content-Security-Policy"} {
		hdr.Del(name)
	}
	if errors.Is(err, filesystem.ErrNotFound) {
		return api.NotFoundError()
	}
	return err
}

// --- helpers ---------------------------------------------------------------

// isPrivate reports whether reading the attachment needs authorization. Only
// public ACLs are readable by anyone: other S3 ACLs, such as
// "authenticated-read" or "bucket-owner-full-control", kept files private in
// the bucket, and files.get now serves every file itself.
func isPrivate(rec *core.Record) bool {
	switch rec.GetString("acl") {
	case "public-read", "public-read-write":
		return false
	}
	return true
}

// RedirectURL is Attachment.redirectUrl: the URL documents use for the
// attachment with the id.
func RedirectURL(id string) string {
	return "/api/attachments.redirect?id=" + id
}

// AttachmentURL is Attachment.url: the redirect for a private attachment,
// which signs a download for the session, and the file's own URL for a
// public one. A nil attachment has no URL.
func AttachmentURL(rec *core.Record) string {
	switch {
	case rec == nil:
		return ""
	case isPrivate(rec):
		return RedirectURL(rec.Id)
	}
	return URLForKey(rec.GetString("key"))
}

// Present mirrors presenters/attachment.ts.
func Present(rec *core.Record) map[string]any {
	key := rec.GetString("key")
	url := AttachmentURL(rec)
	var documentID any
	if d := rec.GetString("documentId"); d != "" {
		documentID = d
	}
	return map[string]any{
		"id":          rec.Id,
		"userId":      rec.GetString("userId"),
		"documentId":  documentID,
		"contentType": rec.GetString("contentType"),
		"name":        AttachmentName(rec),
		"url":         url,
		"size":        rec.GetInt("size"),
	}
}

// HumanBytes formats a size like bytesToHumanReadable in shared/utils/files
// does on the server (binary units).
func HumanBytes(n int64) string {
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
