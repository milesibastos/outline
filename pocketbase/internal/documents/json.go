package documents

// This file is ExportJSONTask (server/queues/tasks/ExportJSONTask.ts).

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"time"

	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/records"
)

// outlineVersion is the Outline release this server ports (package.json),
// which JSON exports record.
const outlineVersion = "1.13.0"

// exportJSON is ExportJSONTask: one JSON file per collection, with its
// documents and attachments, and metadata.json.
func exportJSON(ctx context.Context, app core.App, deps service.Deps, op, user *core.Record, w io.Writer) error {
	if op.GetString("documentId") != "" {
		return errors.New("JSON export unsupported for individual document.")
	}
	var opts exportOptions
	_ = op.UnmarshalJSONField("options", &opts)
	collections, err := exportedCollections(app, deps, op, user, opts)
	if err != nil {
		return err
	}
	team, err := app.FindRecordById("teams", user.GetString("teamId"))
	if err != nil {
		return err
	}
	j := &jsonExport{
		ctx: ctx, app: app, deps: deps,
		includeAttachments: opts.IncludeAttachments == nil || *opts.IncludeAttachments,
		includeEmails:      policy.CanReadEmails(policy.NewActor(user, team)),
		zip:                files.NewArchive(ctx, w, deps.Storage, app.Logger()),
	}

	// One at a time, as Outline does.
	used := map[string]bool{}
	for _, c := range collections {
		name := files.SerializeFilename(c.GetString("name"))
		name = uniqueName(name, name, "", func(s string) bool { return used[s] })
		used[name] = true
		if err := j.addCollection(c, name); err != nil {
			return err
		}
	}

	// The operation's user, deleted ones included.
	var email any
	if u, err := records.FindByPk(app, "users", op.GetString("userId"), true); err != nil {
		return err
	} else if u != nil {
		email = u.GetString("email")
	}
	metadata, err := json.Marshal(struct {
		ExportVersion  int    `json:"exportVersion"`
		Version        string `json:"version"`
		CreatedAt      string `json:"createdAt"`
		CreatedByID    string `json:"createdById"`
		CreatedByEmail any    `json:"createdByEmail"`
	}{1, outlineVersion, time.Now().UTC().Format("2006-01-02T15:04:05.000Z"), op.GetString("userId"), email})
	if err != nil {
		return err
	}
	if err := j.zip.File("metadata.json", metadata, time.Now()); err != nil {
		return err
	}
	return j.zip.Close()
}

// jsonExport is ExportJSONTask writing one archive.
type jsonExport struct {
	ctx                context.Context
	app                core.App
	deps               service.Deps
	includeAttachments bool
	includeEmails      bool
	zip                *files.Archive
}

// collectionJSON is CollectionJSONExport.
type collectionJSON struct {
	Collection  map[string]any            `json:"collection"`
	Documents   map[string]map[string]any `json:"documents"`
	Attachments map[string]map[string]any `json:"attachments"`
}

// addCollection is addCollectionToArchive: it writes <name>.json with the
// collection, its documents and their attachments, and adds the
// attachments' files at their keys.
func (j *jsonExport) addCollection(c *core.Record, name string) error {
	p := &present.Presenter{App: j.app, Content: j.deps.Content, APIVersion: 3}
	presented, err := p.Collection(j.ctx, c, present.CollectionOptions{})
	if err != nil {
		return err
	}
	delete(presented, "url")
	delete(presented, "description")
	structure := structureOf(c)
	if structure == nil {
		structure = []Node{}
	}
	presented["documentStructure"] = structure
	out := collectionJSON{Collection: presented, Documents: map[string]map[string]any{}, Attachments: map[string]map[string]any{}}

	// The collection's own attachments come first.
	data, err := json.Marshal(presented["data"])
	if err != nil {
		return err
	}
	if err := j.addAttachments(out, c.GetString("teamId"), content.Data(data)); err != nil {
		return err
	}
	if err := j.addTree(out, structure); err != nil {
		return err
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		return err
	}
	return j.zip.File(name+".json", encoded, time.Now())
}

// addAttachments adds the attachments data references, when the export
// includes them.
func (j *jsonExport) addAttachments(out collectionJSON, teamID string, data content.Data) error {
	if !j.includeAttachments {
		return nil
	}
	ids := content.AttachmentIDs(data)
	if len(ids) == 0 {
		return nil
	}
	attachments, err := files.FindAttachments(j.app, teamID, ids)
	if err != nil {
		return err
	}
	for _, a := range attachments {
		if err := j.zip.Attachment(a, a.GetString("key")); err != nil {
			return err
		}

		// presentAttachment without its url, with its key.
		out.Attachments[a.Id] = map[string]any{
			"id":          a.Id,
			"userId":      a.GetString("userId"),
			"documentId":  present.Nullable(a.GetString("documentId")),
			"contentType": a.GetString("contentType"),
			"name":        files.AttachmentName(a),
			"size":        a.GetInt("size"),
			"key":         a.GetString("key"),
		}
	}
	return nil
}

// addTree adds the documents of nodes and their children.
func (j *jsonExport) addTree(out collectionJSON, nodes []Node) error {
	for _, n := range nodes {
		d, err := Find(j.app, n.ID, false)
		if err != nil {
			return err
		}
		if d == nil {
			continue
		}
		data, err := content.DocumentData(j.ctx, j.deps.Content, storedContent(d), d.GetString("state"), d.GetString("text"))
		if err != nil {
			return err
		}
		if err := j.addAttachments(out, d.GetString("teamId"), data); err != nil {
			return err
		}
		createdBy, err := records.FindByPk(j.app, "users", d.GetString("createdById"), true)
		if err != nil {
			return err
		}
		var createdByName, createdByEmail any
		if createdBy != nil {
			createdByName = createdBy.GetString("name")
			if j.includeEmails {
				createdByEmail = createdBy.GetString("email")
			}
		}
		out.Documents[d.Id] = map[string]any{
			"id":               d.Id,
			"urlId":            d.GetString("urlId"),
			"title":            d.GetString("title"),
			"icon":             present.Nullable(d.GetString("icon")),
			"color":            present.Nullable(d.GetString("color")),
			"data":             json.RawMessage(data),
			"createdById":      d.GetString("createdById"),
			"createdByName":    createdByName,
			"createdByEmail":   createdByEmail,
			"createdAt":        present.Time(d.GetDateTime("createdAt")),
			"updatedAt":        present.Time(d.GetDateTime("updatedAt")),
			"publishedAt":      present.Time(d.GetDateTime("publishedAt")),
			"fullWidth":        d.GetBool("fullWidth"),
			"parentDocumentId": present.Nullable(d.GetString("parentDocumentId")),
		}
		if len(n.Children) > 0 {
			if err := j.addTree(out, n.Children); err != nil {
				return err
			}
		}
	}
	return nil
}
