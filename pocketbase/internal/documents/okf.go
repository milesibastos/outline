package documents

// This file is OKFHelper (server/models/helpers/OKFHelper.ts).

import (
	"slices"
	"strings"
	"unicode"

	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/jsyaml"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

const (
	// okfVersion is the version of the specification the bundle targets.
	okfVersion = "0.2"

	// okfIndexFileName is the name of the directory listing entry.
	okfIndexFileName = "index.md"
)

// okfIndexEntry is an entry of the root index. An entry with a document
// id is described by that document's summary.
type okfIndexEntry struct {
	title, path, description, documentID string
}

// okfReserved is OKFHelper.isReservedFileName: index.md and log.md cannot
// hold a document.
func okfReserved(fileName string) bool {
	return slices.Contains([]string{"index.md", "log.md"}, strings.ToLower(fileName))
}

// okfFrontmatter is OKFHelper.frontmatter: the YAML block before the
// document's markdown, with its canonical URL on origin. actor is the
// user okfActorID names, if it still exists.
func okfFrontmatter(d *core.Record, summary string, actor *core.Record, origin string) string {
	by := okfActorID(d)
	if actor != nil && actor.GetString("email") != "" {
		by = actor.GetString("email")
	}

	status := "stable"
	switch {
	case d.GetString("archivedAt") != "":
		status = "deprecated"
	case d.GetString("publishedAt") == "":
		status = "draft"
	}

	fm := jsyaml.Mapping{{Key: "type", Value: "Document"}, {Key: "title", Value: displayTitle(d)}}
	if description := singleLine(summary); description != "" {
		fm = append(fm, jsyaml.Pair{Key: "description", Value: description})
	}
	updatedAt, _ := present.Time(d.GetDateTime("updatedAt")).(string)
	fm = append(fm,
		jsyaml.Pair{Key: "resource", Value: origin + urls.DocumentPath(d.GetString("title"), d.GetString("urlId"))},
		jsyaml.Pair{Key: "status", Value: status},
		jsyaml.Pair{Key: "generated", Value: jsyaml.Mapping{{Key: "by", Value: "human:" + by}, {Key: "at", Value: updatedAt}}},
	)
	return okfSerialize(fm)
}

// okfActorID is the id of the user the frontmatter credits: whoever last
// changed the document, or else created it.
func okfActorID(d *core.Record) string {
	if id := d.GetString("lastModifiedById"); id != "" {
		return id
	}
	return d.GetString("createdById")
}

// okfRootIndex is OKFHelper.rootIndex: the bundle's index.md, which
// declares the format version and lists the entries under heading.
func okfRootIndex(heading string, entries []okfIndexEntry) string {
	lines := make([]string, len(entries))
	for i, e := range entries {
		lines[i] = "* [" + e.title + "](" + urls.EncodeURI(e.path) + ")"
		if description := singleLine(e.description); description != "" {
			lines[i] += " - " + description
		}
	}
	return okfSerialize(jsyaml.Mapping{{Key: "okf_version", Value: okfVersion}}) + "# " + heading + "\n\n" + strings.Join(lines, "\n") + "\n"
}

func okfSerialize(m jsyaml.Mapping) string {
	return "---\n" + jsyaml.Dump(m) + "---\n\n"
}

// singleLine is OKFHelper.singleLine: runs of whitespace as one space,
// trimmed.
func singleLine(s string) string {
	return strings.Join(strings.FieldsFunc(s, isJSSpace), " ")
}

// isJSSpace reports whether r matches \s in a JavaScript regular
// expression, which includes U+FEFF but not U+0085 as unicode.IsSpace does.
func isJSSpace(r rune) bool {
	return r == 0xFEFF || (r != 0x85 && unicode.IsSpace(r))
}
