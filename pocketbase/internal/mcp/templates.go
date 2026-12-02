package mcp

import (
	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/collections"
)

// This file ports server/mcp/tools/templates.ts.

func templateTools(c *call) []*Tool {
	if !c.can("templates.list") {
		return nil
	}
	return []*Tool{{
		Name:        "list_templates",
		Title:       "List templates",
		Description: `Lists document templates the user has access to, including workspace-wide templates and templates within accessible collections. To create a document from a template unchanged, pass its ID as templateId to create_document. To read or adapt the template body, use fetch with resource "template", then pass the modified text as the text parameter to create_document.`,
		Annotations: ReadOnly,
		Input: append(Schema{
			{Name: "collectionId", Kind: String, Optional: true, EmptyAsMissing: true, Description: "A collection ID to filter templates by. Omit to include workspace-wide templates and templates from all accessible collections."},
		}, pagination...),
		Run: c.listTemplates,
	}}
}

// presentTemplate is the tools' presentTemplate, from the API's template,
// with an absolute URL.
func (c *call) presentTemplate(t map[string]any) map[string]any {
	return map[string]any{
		"id":           t["id"],
		"url":          c.absolute(asString(t["url"])),
		"title":        t["title"],
		"collectionId": t["collectionId"],
		"updatedAt":    t["updatedAt"],
	}
}

func (c *call) listTemplates(args Args) (*Result, error) {
	offset, limit := page(args)
	body := map[string]any{"offset": offset, "limit": limit, "sort": "updatedAt", "direction": "DESC"}
	if id := args.String("collectionId"); id != "" {
		// The API takes the collection's uuid, where the tool also takes a
		// urlId.
		rec, err := collections.Find(c.E.App, id, false)
		if err != nil {
			return nil, err
		}
		if rec == nil {
			return nil, api.AuthorizationError()
		}
		body["collectionId"] = rec.Id
	}
	var templates []map[string]any
	if err := c.api("templates.list", body, &templates); err != nil {
		return nil, err
	}
	out := make([]map[string]any, len(templates))
	for i, t := range templates {
		out[i] = c.presentTemplate(t)
	}
	return SuccessList(out), nil
}
