package content

import (
	"cmp"
	"encoding/json"
	"regexp"
	"strings"
)

// attachmentRedirectRe is attachmentRedirectRegex: the URL files.redirectURL
// gives an attachment.
var attachmentRedirectRe = regexp.MustCompile(`(?i)/api/attachments\.redirect\?id=([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})`)

// AttachmentIDs is ProsemirrorHelper.parseAttachmentIds: the attachments
// that the document's links, images, videos and attachment nodes point at,
// lowercase and possibly repeated. Content that is not valid JSON has none.
func AttachmentIDs(data Data) []string {
	var doc pmNode
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil
	}
	var ids []string
	add := func(attrs pmAttrs, name string) {
		url, _ := attrs[name].(string)
		ids = append(ids, TextAttachmentIDs(url)...)
	}
	var walk func(n pmNode)
	walk = func(n pmNode) {
		for _, m := range n.Marks {
			if m.Type == "link" {
				add(m.Attrs, "href")
			}
		}
		switch n.Type {
		case "image", "video":
			add(n.Attrs, "src")
		case "attachment":
			add(n.Attrs, "href")
		}
		for _, c := range n.Content {
			walk(c)
		}
	}
	walk(doc)
	return ids
}

// TextAttachmentIDs are the attachments whose redirect URLs text holds,
// lowercase and possibly repeated.
func TextAttachmentIDs(text string) []string {
	var ids []string
	for _, m := range attachmentRedirectRe.FindAllStringSubmatch(text, -1) {
		ids = append(ids, strings.ToLower(m[1]))
	}
	return ids
}

// SignTextAttachments is the replacement of
// TextHelper.attachmentsToSignedUrls: each redirect URL in text of an
// attachment in signed, by id, becomes its signed URL.
func SignTextAttachments(text string, signed map[string]string) string {
	if len(signed) == 0 {
		return text
	}
	return attachmentRedirectRe.ReplaceAllStringFunc(text, func(m string) string {
		id := strings.ToLower(attachmentRedirectRe.FindStringSubmatch(m)[1])
		if url, ok := signed[id]; ok {
			return url
		}
		return m
	})
}

// pmNode is the part of a ProseMirror node that holds links and text.
type pmNode struct {
	Type    string   `json:"type"`
	Text    pmText   `json:"text"`
	Attrs   pmAttrs  `json:"attrs"`
	Marks   []pmMark `json:"marks"`
	Content []pmNode `json:"content"`
}

// pmText is a node's text, read loosely like pmAttrs: a text that is not a
// string is empty, rather than hiding the document's links.
type pmText string

func (t *pmText) UnmarshalJSON(data []byte) error {
	var s string
	if json.Unmarshal(data, &s) == nil {
		*t = pmText(s)
	}
	return nil
}

type pmMark struct {
	Type  string  `json:"type"`
	Attrs pmAttrs `json:"attrs"`
}

// pmAttrs are a node's or mark's attributes. They are read loosely, so that
// one attribute of an unexpected type does not hide the document's links.
type pmAttrs map[string]any

// ImageSource is a URL that a document embeds, which an import copies to an
// attachment, and the name of that attachment.
type ImageSource struct{ URL, Name string }

// ImageSources lists what ProsemirrorHelper.replaceImagesWithAttachments
// copies: the srcs of the document's images and videos, named by their alt
// or else their type, then the data: URLs of its links, named by their
// text or else "file". An ordinary link refers to a page, not a file the
// document should take a copy of. Content that is not valid JSON has none.
func ImageSources(data Data) []ImageSource {
	var media, links []ImageSource
	walkDoc(data, func(n pmNode) {
		if isMedia(n.Type) {
			media = append(media, mediaSource(n))
		}

		// Only the first link mark counts, as in Outline.
		for _, m := range n.Marks {
			if m.Type != "link" {
				continue
			}
			if href, _ := m.Attrs["href"].(string); strings.HasPrefix(href, "data:") {
				links = append(links, ImageSource{href, cmp.Or(n.textContent(), "file")})
			}
			break
		}
	})
	return append(media, links...)
}

// Images is parseImages on the parsed Markdown: the srcs of the document's
// images, each once with the name of its first image, named as
// ImageSources names them. Unlike ImageSources, it leaves out videos and
// data: links, which TextHelper.replaceImagesWithAttachments does not copy,
// and repeated srcs, which would shorten the time CopyToAttachments gives
// each download.
func Images(data Data) []ImageSource {
	var images []ImageSource
	seen := map[string]bool{}
	walkDoc(data, func(n pmNode) {
		if n.Type != "image" {
			return
		}
		s := mediaSource(n)
		if !seen[s.URL] {
			seen[s.URL] = true
			images = append(images, s)
		}
	})
	return images
}

// mediaSource is an image's or video's src, named by its alt or else its
// type.
func mediaSource(n pmNode) ImageSource {
	src, _ := n.Attrs["src"].(string)
	name, ok := n.Attrs["alt"].(string)
	if !ok {
		name = n.Type
	}
	return ImageSource{src, name}
}

// walkDoc visits every node of data, parents first. Content that is not
// valid JSON has none.
func walkDoc(data Data, visit func(n pmNode)) {
	var doc pmNode
	if err := json.Unmarshal(data, &doc); err != nil {
		return
	}
	var walk func(n pmNode)
	walk = func(n pmNode) {
		visit(n)
		for _, c := range n.Content {
			walk(c)
		}
	}
	walk(doc)
}

// ReplaceImageSources is the rewrite of replaceImagesWithAttachments: the
// image and video srcs and the link hrefs found in urls point at their
// replacements. As in Outline, the marks of images and videos stay.
func ReplaceImageSources(urls map[string]string) Rewrite {
	replace := func(attrs map[string]any, key string) {
		if s, ok := attrs[key].(string); ok {
			if to, found := urls[s]; found {
				attrs[key] = to
			}
		}
	}
	return func(n map[string]any) {
		if t, _ := n["type"].(string); isMedia(t) {
			if attrs, ok := n["attrs"].(map[string]any); ok {
				replace(attrs, "src")
			}
			return
		}
		marks, _ := n["marks"].([]any)
		for _, m := range marks {
			if mark, _ := m.(map[string]any); mark["type"] == "link" {
				if attrs, ok := mark["attrs"].(map[string]any); ok {
					replace(attrs, "href")
				}
			}
		}
	}
}

func isMedia(nodeType string) bool { return nodeType == "image" || nodeType == "video" }

// textContent is Node.textContent: the text of n and its descendants.
func (n pmNode) textContent() string {
	var b strings.Builder
	var walk func(n pmNode)
	walk = func(n pmNode) {
		b.WriteString(string(n.Text))
		for _, c := range n.Content {
			walk(c)
		}
	}
	walk(n)
	return b.String()
}
