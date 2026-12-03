package urls

import (
	"net/url"
	"slices"
	"strings"
)

// ParseDocumentSlug is parseDocumentSlug in shared/utils/parseDocumentSlug.ts:
// the path segment after "doc" in a document link, which is the document's
// slug or id, or "" when there is none. A path is read on baseURL.
func ParseDocumentSlug(baseURL, link string) string {
	if strings.HasPrefix(link, "/") {
		link = baseURL + link
	}
	u, err := url.Parse(link)
	if err != nil || u.Scheme == "" {
		return ""
	}
	split := strings.Split(u.EscapedPath(), "/")
	i := slices.Index(split, "doc")
	if i < 0 || i+1 >= len(split) {
		return ""
	}
	return split[i+1]
}
