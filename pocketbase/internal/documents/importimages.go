package documents

// This file is ProsemirrorHelper.replaceImagesWithAttachments
// (server/models/helpers/ProsemirrorHelper.tsx), which documentImporter runs
// between converting a file and serializing the document.

import (
	"cmp"
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

// pmNode is a ProseMirror node as JSON, with the fields the image copy
// reads. Other fields are kept as they are.
type pmNode map[string]any

func (n pmNode) typeName() string { s, _ := n["type"].(string); return s }

func (n pmNode) attr(key string) (any, bool) {
	attrs, _ := n["attrs"].(map[string]any)
	v, ok := attrs[key]
	return v, ok
}

func (n pmNode) setAttr(key string, v any) {
	attrs, _ := n["attrs"].(map[string]any)
	if attrs == nil {
		attrs = map[string]any{}
		n["attrs"] = attrs
	}
	attrs[key] = v
}

func (n pmNode) children() []pmNode { return nodes(n["content"]) }
func (n pmNode) marks() []pmNode    { return nodes(n["marks"]) }

func nodes(v any) []pmNode {
	list, _ := v.([]any)
	out := make([]pmNode, 0, len(list))
	for _, item := range list {
		if m, ok := item.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

// isMedia reports whether n is an image or a video, whose src is copied.
func (n pmNode) isMedia() bool { return n.typeName() == "image" || n.typeName() == "video" }

// link is n's link mark, if it has one.
func (n pmNode) link() pmNode {
	for _, m := range n.marks() {
		if m.typeName() == "link" {
			return m
		}
	}
	return nil
}

// textContent is Node.textContent: the text of n and its descendants.
func (n pmNode) textContent() string {
	if text, ok := n["text"].(string); ok {
		return text
	}
	var b strings.Builder
	for _, c := range n.children() {
		b.WriteString(c.textContent())
	}
	return b.String()
}

// imageSource is a URL to copy, and the name of its attachment.
type imageSource struct{ href, name string }

// stringAttr is String(value ?? fallback).
func stringAttr(v any, ok bool, fallback string) string {
	if !ok || v == nil {
		return fallback
	}
	if s, isString := v.(string); isString {
		return s
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// imageSources lists the srcs of the document's images and videos, then
// the data: URLs of its links. An ordinary link refers to a page, not a
// file the document should take a copy of.
func imageSources(doc pmNode) []imageSource {
	var media, links []imageSource
	var walk func(n pmNode)
	walk = func(n pmNode) {
		if n.isMedia() {
			src, ok := n.attr("src")
			alt, altOK := n.attr("alt")
			media = append(media, imageSource{stringAttr(src, ok, ""), stringAttr(alt, altOK, n.typeName())})
		}
		if link := n.link(); link != nil {
			href, ok := link.attr("href")
			if s := stringAttr(href, ok, ""); strings.HasPrefix(s, "data:") {
				name := n.textContent()
				if name == "" {
					name = "file"
				}
				links = append(links, imageSource{s, name})
			}
		}
		for _, c := range n.children() {
			walk(c)
		}
	}
	for _, c := range doc.children() {
		walk(c)
	}
	return append(media, links...)
}

// replaceImageSources points the images, videos and links whose URL is in
// redirects at their attachments. As in Outline, an image's or video's own
// marks are left as they are.
func replaceImageSources(n pmNode, redirects map[string]string) {
	for _, c := range n.children() {
		if c.isMedia() {
			src, ok := c.attr("src")
			if to, found := redirects[stringAttr(src, ok, "")]; found {
				c.setAttr("src", to)
			}
			continue
		}
		if link := c.link(); link != nil {
			href, ok := link.attr("href")
			if to, found := redirects[stringAttr(href, ok, "")]; found {
				link.setAttr("href", to)
			}
		}
		replaceImageSources(c, redirects)
	}
}

// imageCopyBatch is how many images an import downloads at once.
const imageCopyBatch = 10

// replaceImagesWithAttachments copies the document's external images and
// videos, and the files of its data: links, to attachments of the actor,
// and points them at the attachments. URLs that are not absolute or point
// at this server are left, and so is any file that fails to download.
// Downloads run ten at a time and share the request timeout, at most 10
// seconds each.
func replaceImagesWithAttachments(r *service.Request, deps service.Deps, doc content.Data) (content.Data, error) {
	var root pmNode
	if err := json.Unmarshal(doc, &root); err != nil {
		return nil, err
	}
	sources := imageSources(root)
	if len(sources) == 0 {
		return doc, nil
	}
	total := cmp.Or(deps.Files.RequestTimeout, 10*time.Second)
	timeout := min(total/time.Duration(len(sources)), 10*time.Second)

	// Each URL is copied once.
	var pending []imageSource
	seen := map[string]bool{}
	for _, s := range sources {
		if seen[s.href] || !isAbsoluteURL(s.href) || urls.IsInternal(deps.Files.URL, s.href) {
			continue
		}
		seen[s.href] = true
		pending = append(pending, s)
	}

	actor := files.ActorFor(r.Actor)
	redirects := map[string]string{}
	var mu sync.Mutex
	for start := 0; start < len(pending); start += imageCopyBatch {
		var wg sync.WaitGroup
		for _, s := range pending[start:min(start+imageCopyBatch, len(pending))] {
			wg.Go(func() {
				ctx, cancel := context.WithTimeout(r.Ctx, timeout)
				defer cancel()
				rec, err := copyImage(ctx, r.E.App, deps, actor, s)
				if err != nil {
					r.E.App.Logger().Warn("Failed to download image for attachment", "src", loggedSource(s.href), "error", err)
					return
				}
				mu.Lock()
				redirects[s.href] = files.RedirectURL(rec.Id)
				mu.Unlock()
			})
		}
		wg.Wait()
	}
	if len(redirects) == 0 {
		return doc, nil
	}
	replaceImageSources(root, redirects)
	return json.Marshal(root)
}

func copyImage(ctx context.Context, app core.App, deps service.Deps, actor *files.Actor, s imageSource) (*core.Record, error) {
	return files.CreateFromURL(ctx, app, *deps.Files, deps.Storage, actor, s.name, s.href, files.PresetDocumentAttachment)
}

// isAbsoluteURL approximates URL.canParse without a base: a scheme and,
// for hierarchical URLs, a host.
func isAbsoluteURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && u.Scheme != "" && (u.Opaque != "" || u.Host != "")
}

// loggedSource shortens a data: URL for the logs.
func loggedSource(href string) string {
	if strings.HasPrefix(href, "data:") {
		if i := strings.IndexByte(href, ','); i >= 0 {
			return href[:i+1] + "…"
		}
	}
	return href
}
