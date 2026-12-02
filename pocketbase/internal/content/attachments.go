package content

import (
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
	add := func(url string) {
		for _, m := range attachmentRedirectRe.FindAllStringSubmatch(url, -1) {
			ids = append(ids, strings.ToLower(m[1]))
		}
	}
	var walk func(n pmNode)
	walk = func(n pmNode) {
		for _, m := range n.Marks {
			if m.Type == "link" {
				add(m.Attrs.Href)
			}
		}
		switch n.Type {
		case "image", "video":
			add(n.Attrs.Src)
		case "attachment":
			add(n.Attrs.Href)
		}
		for _, c := range n.Content {
			walk(c)
		}
	}
	walk(doc)
	return ids
}

// pmNode is the part of a ProseMirror node that holds links.
type pmNode struct {
	Type    string   `json:"type"`
	Attrs   pmAttrs  `json:"attrs"`
	Marks   []pmMark `json:"marks"`
	Content []pmNode `json:"content"`
}

type pmMark struct {
	Type  string  `json:"type"`
	Attrs pmAttrs `json:"attrs"`
}

type pmAttrs struct {
	Href string `json:"href"`
	Src  string `json:"src"`
}
