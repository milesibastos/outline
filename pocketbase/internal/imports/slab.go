package imports

// This file is the Slab importer (plugins/slab/server): SlabImportsProcessor
// and SlabAPIImportTask, the Markdown importer with the quirks of Slab's
// export.

import (
	"net/url"
	"path"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

var slabImporter = markdownImporter("slab", "SlabImportsProcessor", "SlabAPIImportTask", markdownHooks{
	// Slab does not treat a document's first heading as its title: the
	// file name is.
	keepHeading:  true,
	rootNodes:    slabRootNodes,
	linkResolver: slabLinkResolver,
	transform:    slabTransform,
})

// slabTransform is convertSlabFileLinks, the transformDocument of the Slab
// importer, in the sidecar: links to files hosted by Slab become
// attachments.
const slabTransform = "slab"

// slabRootNodes is SlabAPIImportTask.resolveCollectionRootNodes: a Slab
// export wraps the workspace in one folder named "slab", whose folders are
// the collections.
func slabRootNodes(nodes []*zipNode) []*zipNode {
	if len(nodes) == 1 && len(nodes[0].Children) > 0 && strings.ToLower(nodes[0].Title) == "slab" {
		return nodes[0].Children
	}
	return nodes
}

// slabPostPath is the path of a Slab post link.
var slabPostPath = regexp.MustCompile(`^/posts/([^/]+)/?$`)

// slugFromPostURL is slugFromPostUrl: the slug of the post a Slab post URL
// points to, e.g. "my-post-title" for
// https://team.slab.com/posts/my-post-title-w7rkjimy, whose last hyphenated
// segment is the post id. Slab writes mentions as links with only the post
// id, whose slug comes from the label, the post's title. It is false when
// the URL is not a Slab post link.
func slugFromPostURL(href, label string) (string, bool) {
	u, err := url.Parse(href)
	if err != nil || !u.IsAbs() || !strings.HasSuffix(strings.ToLower(u.Hostname()), ".slab.com") {
		return "", false
	}

	// The path's dot segments are resolved, and a segment that does not
	// decode to UTF-8 is refused, as URL and decodeURIComponent do.
	m := slabPostPath.FindStringSubmatch(path.Clean(u.EscapedPath()))
	if m == nil {
		return "", false
	}
	segment, err := url.PathUnescape(m[1])
	if err != nil || !utf8.ValidString(segment) {
		return "", false
	}

	// Slugify again, so that the slug matches slugified titles when Slab
	// keeps an emoji or an accented letter in it.
	name := label
	if i := strings.LastIndex(segment, "-"); i > 0 {
		name = segment[:i]
	}
	slug := urls.Slugify(name)
	return slug, slug != ""
}

// unhyphenate removes the hyphens of a slug before slugs are compared: Slab
// puts one between letters and digits ("q-3-roadmap"), slugify does not
// ("q3-roadmap").
func unhyphenate(slug string) string {
	return strings.ReplaceAll(slug, "-", "")
}

// slabLinkResolver is SlabAPIImportTask.resolveLinkedDocument: links
// between posts point back at the Slab workspace and carry no post ids, so
// their slug is compared with the slugified titles of the documents,
// exactly, then without hyphens. A slug that several documents have is not
// resolved. The slugs are worked out at the first link, once per task.
func slabLinkResolver(docMap map[string]string) linkResolver {
	var exact, unhyphenated map[string]string
	return func(href, label string) (string, bool) {
		slug, ok := slugFromPostURL(href, label)
		if !ok {
			return "", false
		}
		if exact == nil {
			exact, unhyphenated = documentsBySlug(docMap)
		}
		id, ok := exact[slug]
		if !ok {
			id = unhyphenated[unhyphenate(slug)]
		}
		return id, id != ""
	}
}

// documentsBySlug is documentsBySlug: the external id of each document by
// the slug of its title, with and without hyphens. A slug that several
// documents have maps to "".
func documentsBySlug(docMap map[string]string) (exact, unhyphenated map[string]string) {
	exact, unhyphenated = map[string]string{}, map[string]string{}
	add := func(m map[string]string, slug, id string) {
		if _, taken := m[slug]; taken {
			id = ""
		}
		m[slug] = id
	}
	for pathInZip, id := range docMap {
		// The slug of the title the document is imported with. A document
		// with no markdown file is a folder, whose name keeps its dots as
		// zipTree titles it: "v1.2/" is "v1.2", not "v1".
		name := path.Base(pathInZip)
		title := files.DeserializeFilename(name)
		if isMarkdownName(name) {
			title = nodeTitle(name)
		}
		if slug := urls.Slugify(title); slug != "" {
			add(exact, slug, id)
			add(unhyphenated, unhyphenate(slug), id)
		}
	}
	return exact, unhyphenated
}
