package documents

// This file is OKFHelper (server/models/helpers/OKFHelper.ts), with
// Document.getSummary and Team.url, which it needs.

import (
	"context"
	"net/url"
	"slices"
	"strings"

	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/jsyaml"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
	"github.com/milesibastos/outline/pocketbase/records"
)

const (
	// okfVersion is the version of the specification the bundle targets.
	okfVersion = "0.2"

	// okfIndexFileName is the name of the directory listing entry.
	okfIndexFileName = "index.md"
)

// okfIndexEntry is an entry of the root index.
type okfIndexEntry struct {
	title, path, description string
}

// okfReserved is OKFHelper.isReservedFileName: index.md and log.md cannot
// hold a document.
func okfReserved(fileName string) bool {
	return slices.Contains([]string{"index.md", "log.md"}, strings.ToLower(fileName))
}

// okfFrontmatter is OKFHelper.frontmatter: the YAML block before the
// document's markdown, with its canonical URL on origin.
func okfFrontmatter(ctx context.Context, app core.App, conv content.Converter, d *core.Record, data content.Data, origin string) (string, error) {
	summary, err := summaryOf(ctx, conv, d, data)
	if err != nil {
		return "", err
	}

	// The document's updatedBy, or its createdBy, deleted users included.
	actorID := d.GetString("lastModifiedById")
	if actorID == "" {
		actorID = d.GetString("createdById")
	}
	by := actorID
	if actor, err := records.FindByPk(app, "users", actorID, true); err != nil {
		return "", err
	} else if actor != nil && actor.GetString("email") != "" {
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
	return okfSerialize(fm), nil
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
	return strings.Join(strings.Fields(s), " ")
}

// documentSummary is Document.getSummary.
func documentSummary(ctx context.Context, conv content.Converter, d *core.Record) (string, error) {
	data, err := content.DocumentData(ctx, conv, storedContent(d), d.GetString("state"), d.GetString("text"))
	if err != nil {
		return "", err
	}
	return summaryOf(ctx, conv, d, data)
}

// summaryOf is Document.getSummary for a document whose content is data:
// its summary, or else the first line of its plain text with a version,
// the second without one, as Outline does.
func summaryOf(ctx context.Context, conv content.Converter, d *core.Record, data content.Data) (string, error) {
	if summary := d.GetString("summary"); summary != "" {
		return summary, nil
	}
	text, err := conv.ProsemirrorToPlainText(ctx, data)
	if err != nil {
		return "", err
	}
	var lines []string
	for line := range strings.SplitSeq(text, "\n") {
		if line != "" {
			lines = append(lines, line)
		}
	}
	i := 1
	if d.GetInt("version") != 0 {
		i = 0
	}
	if i >= len(lines) {
		return "", nil
	}
	return lines[i], nil
}

// teamURL is Team.url for a self-hosted server: the team's custom domain
// on base's scheme and port, or base.
func teamURL(app core.App, teamID, base string) (string, error) {
	team, err := app.FindRecordById("teams", teamID)
	if err != nil {
		return "", err
	}
	domain := team.GetString("domain")
	if domain == "" {
		return base, nil
	}
	u, err := url.Parse(base)
	if err != nil {
		return "", err
	}
	if port := u.Port(); port != "" {
		domain += ":" + port
	}
	return u.Scheme + "://" + domain, nil
}
