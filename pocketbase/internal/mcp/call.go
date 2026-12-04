package mcp

import (
	"net/http"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/oauth"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/teams"
)

// call is what the tools of one MCP request share: the authenticated
// request, as an API endpoint sees it, and the scopes of its credential.
type call struct {
	*service.Request
	deps   service.Deps
	files  files.Config
	team   *core.Record
	scopes []string

	// origin is the deployment's origin, for absolute URLs (getIssuer).
	origin string

	// mux serves API requests (see api).
	mux func() (http.Handler, error)
}

func newCall(e *core.RequestEvent, deps service.Deps, filesConfig files.Config, mux func() (http.Handler, error)) *call {
	_, team := auth.CurrentUser(e)

	// An API key without a scope reaches everything.
	scopes := auth.CurrentScope(e)
	if scopes == nil {
		scopes = []string{"*"}
	}
	return &call{
		Request: service.NewRequest(e, deps),
		deps:    deps,
		files:   filesConfig,
		team:    team,
		scopes:  scopes,
		origin:  oauth.Issuer(e, deps.Auth),
		mux:     mux,
	}
}

// can is AuthenticationHelper.canAccess: whether the scopes reach an API
// method, such as "documents.list". Tools are only listed when they do.
func (c *call) can(method string) bool { return api.CanAccess(method, c.scopes) }

// server is createMcpServer: the server with the tools the scopes allow.
func (c *call) server() (*Server, error) {
	instructions := defaultInstructions
	if guidance := c.team.GetString("guidanceMCP"); guidance != "" {
		instructions += "\n\n" + guidance
	}
	s := &Server{
		Info: Implementation{
			Name:       "outline",
			Title:      "Outline",
			Version:    teams.Version,
			WebsiteURL: c.origin,
			Icons: []Icon{
				{Src: c.origin + "/images/icon-192.png", MimeType: "image/png", Sizes: []string{"192x192"}},
				{Src: c.origin + "/images/icon-512.png", MimeType: "image/png", Sizes: []string{"512x512"}},
			},
		},
		Instructions: instructions,

		// Tool arguments are flat, so a large element count is never
		// legitimate.
		MaxToolInputElements: 1000,
	}
	s.AddResource(iconsResource())
	if err := s.addSkills(); err != nil {
		return nil, err
	}
	for _, register := range toolGroups {
		for _, t := range register(c) {
			s.AddTool(t)
		}
	}
	return s, nil
}

// toolGroups register the tools, in the order of createMcpServer. Each
// returns the tools the call's scopes allow.
var toolGroups = []func(c *call) []*Tool{
	attachmentTools,
	collectionTools,
	commentTools,
	documentTools,
	fetchTools,
	revisionTools,
	templateTools,
	userTools,
}

const defaultInstructions = `Document markdown content must not begin with a top-level heading (H1) — the title is stored as a separate field, so set it via the title parameter and start the content with body text or a lower-level heading instead.

Document and collection markdown support @mentions using the syntax: @[Display Name](mention://user/userId). For example: @[John Doe](mention://user/c9a1b2e3-...). Use the "list_users" tool to find user IDs.

Read images and attachments with the "fetch" tool by setting resource to "attachment" and passing either the attachment ID or an /api/attachments.redirect?id=... URL; the tool will return a signed URL for download.

Base64-encoded images are supported in document content for all formats. When creating a document from HTML that includes images or videos, pass the markup with format "html" — remote URLs and base64 media are imported as attachments automatically. Do not convert such HTML to markdown, and do not upload the HTML file itself as an attachment.

Each user can have a personal collection, marked with isPersonal. It is private to that user, cannot be shared as a collection, and cannot be renamed or archived. Use the collectionId "personal" in create_document, move_document or update_document to place a document in it; the collection is created if it does not exist yet.

When asked to create a document that follows a template, use the "list_templates" tool to find a matching template. To use it unchanged, pass its ID as templateId to "create_document" and the new document is pre-filled from it. To adapt it first, read its body with the "fetch" tool (resource "template"), modify it, and pass the result as the text parameter to "create_document".`
