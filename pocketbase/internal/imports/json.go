package imports

// This file is the JSON importer: JSONImportsProcessor and JSONAPIImportTask
// (server/queues), which import the zip of a JSON export.

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/google/uuid"

	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/records"
)

var jsonImporter = &Importer{
	Service:          "json",
	Processor:        "JSONImportsProcessor",
	Task:             "JSONAPIImportTask",
	TasksInput:       archiveTasksInput("JSON"),
	ProcessBootstrap: jsonBootstrap,
	ProcessPage:      jsonPage,
	Finish:           archiveFinish("JSON"),
}

// archiveScratch is JSONImportScratch, and the part of
// MarkdownImportScratch it shares: the uploaded zip, and the attachments the
// bootstrap found in it.
type archiveScratch struct {
	StorageKey string         `json:"storageKey"`
	Manifest   []manifestItem `json:"manifest,omitempty"`
}

// manifestItem is JSONAttachmentManifestItem and
// MarkdownAttachmentManifestItem: a file of the archive, and the id of the
// attachment it becomes. ExternalID is the attachment's id in a JSON export.
type manifestItem struct {
	ID         string `json:"id"`
	ExternalID string `json:"externalId,omitempty"`
	Name       string `json:"name"`
	MimeType   string `json:"mimeType"`
	PathInZip  string `json:"pathInZip"`
}

// archiveTasksInput is buildTasksInput of an importer that reads an
// uploaded archive: one bootstrap item, for the import's placeholder.
func archiveTasksInput(kind string) func(context.Context, *Run) ([]json.RawMessage, error) {
	return func(_ context.Context, run *Run) ([]json.RawMessage, error) {
		imp := run.Import
		scratch, err := scratchOf[archiveScratch](imp)
		if err != nil {
			return nil, err
		}
		if scratch.StorageKey == "" {
			return nil, fmt.Errorf("%s import is missing scratch.storageKey for the bootstrap phase", kind)
		}
		roots, err := rootItems(imp)
		if err != nil {
			return nil, err
		}
		item, err := json.Marshal(TaskItem{ExternalID: roots[0].ExternalID})
		return []json.RawMessage{item}, err
	}
}

// archiveFinish is onAllTasksCompleted of an importer that reads an
// uploaded archive: the attachments of the manifest are created from the
// files of the zip.
func archiveFinish(kind string) func(ctx context.Context, run *Run) error {
	return func(ctx context.Context, run *Run) error {
		scratch, err := scratchOf[archiveScratch](run.Import)
		if err != nil {
			return err
		}
		return createManifestAttachments(ctx, run, scratch, kind)
	}
}

// scratchOf decodes the import's scratch, which is empty once it
// completed.
func scratchOf[T any](imp *core.Record) (T, error) {
	var s T
	raw := records.JSON(imp, "scratch")
	if raw == nil {
		return s, nil
	}
	return s, json.Unmarshal(raw, &s)
}

// jsonPageItem is JSONPageImportTaskInputItem: a document of the export,
// with its children, which the tasks of the next depth read. The children
// stay encoded, as each depth only passes them on.
type jsonPageItem struct {
	TaskItem
	Title          string            `json:"title"`
	URLID          string            `json:"urlId,omitempty"`
	Icon           string            `json:"icon,omitempty"`
	Color          string            `json:"color,omitempty"`
	Data           content.Data      `json:"data,omitempty"`
	CreatedByID    string            `json:"createdById,omitempty"`
	CreatedByName  string            `json:"createdByName,omitempty"`
	CreatedByEmail string            `json:"createdByEmail,omitempty"`
	CreatedAt      string            `json:"createdAt,omitempty"`
	UpdatedAt      string            `json:"updatedAt,omitempty"`
	PublishedAt    string            `json:"publishedAt,omitempty"`
	Children       []json.RawMessage `json:"children,omitempty"`
}

// jsonCollection is CollectionJSONExport, with the documents and
// attachments in the order the export lists them.
type jsonCollection struct {
	Collection  jsonCollectionInfo
	Documents   []jsonDocument
	Attachments []jsonAttachment
}

type jsonCollectionInfo struct {
	ID                string        `json:"id"`
	URLID             string        `json:"urlId"`
	Name              string        `json:"name"`
	Icon              string        `json:"icon"`
	Color             string        `json:"color"`
	Data              content.Data  `json:"data"`
	DocumentStructure []jsonNavNode `json:"documentStructure"`
}

type jsonNavNode struct {
	ID       string        `json:"id"`
	Children []jsonNavNode `json:"children"`
}

// jsonDocument is DocumentJSONExport.
type jsonDocument struct {
	ID               string       `json:"id"`
	URLID            string       `json:"urlId"`
	Title            string       `json:"title"`
	Icon             string       `json:"icon"`
	Emoji            string       `json:"emoji"`
	Color            string       `json:"color"`
	Data             content.Data `json:"data"`
	CreatedByID      string       `json:"createdById"`
	CreatedByName    string       `json:"createdByName"`
	CreatedByEmail   string       `json:"createdByEmail"`
	CreatedAt        string       `json:"createdAt"`
	UpdatedAt        string       `json:"updatedAt"`
	PublishedAt      string       `json:"publishedAt"`
	ParentDocumentID string       `json:"parentDocumentId"`
}

// jsonAttachment is AttachmentJSONExport.
type jsonAttachment struct {
	ID          string `json:"id"`
	ContentType string `json:"contentType"`
	Name        string `json:"name"`
	Key         string `json:"key"`
}

func (c *jsonCollection) UnmarshalJSON(data []byte) error {
	var raw struct {
		Collection  jsonCollectionInfo `json:"collection"`
		Documents   json.RawMessage    `json:"documents"`
		Attachments json.RawMessage    `json:"attachments"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	c.Collection = raw.Collection
	var err error
	if c.Documents, err = orderedValues[jsonDocument](raw.Documents); err != nil {
		return err
	}
	c.Attachments, err = orderedValues[jsonAttachment](raw.Attachments)
	return err
}

// orderedValues decodes a JSON object's values in the order they are
// written, as Object.values does with keys that are not numbers. null is
// no values.
func orderedValues[T any](data json.RawMessage) ([]T, error) {
	if len(data) == 0 || string(data) == "null" {
		return nil, nil
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	var out []T
	for dec.More() {
		if _, err := dec.Token(); err != nil {
			return nil, err
		}
		var v T
		if err := dec.Decode(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

// orEmptyDoc is data, or an empty document when there is none.
func orEmptyDoc(data content.Data) content.Data {
	if len(data) == 0 || string(data) == "null" {
		return content.Empty
	}
	return data
}

// jsonBootstrap is JSONAPIImportTask.processBootstrap: the collection files
// of the zip become the import's root nodes and the bootstrap's output,
// their attachments its manifest, and their top documents the next tasks.
func jsonBootstrap(ctx context.Context, run *Run) (*Processed, error) {
	scratch, err := scratchOf[archiveScratch](run.Import)
	if err != nil {
		return nil, err
	}
	if scratch.StorageKey == "" {
		return nil, fmt.Errorf("JSON import is missing scratch.storageKey")
	}
	maxSize := run.Deps.Files.MaxUploadSize(files.PresetWorkspaceImport)
	parsed := map[string]jsonCollection{}
	var tree *zipNode
	err = withStoredFile(ctx, run.Deps.Storage, scratch.StorageKey, func(zipPath string) error {
		var err error
		tree, err = zipTree(zipPath, zipLimits{MaxEntries: maxZipEntries, MaxTotalSize: maxSize}, func(n *zipNode, e *zipEntry) error {
			if strings.ToLower(path.Ext(n.Name)) != ".json" {
				return nil
			}
			data, err := e.Read(maxSize)
			if err != nil {
				return err
			}

			// metadata.json is only logged by Outline.
			if n.PathInZip == "metadata.json" {
				return nil
			}

			// Only the files at the top of the zip are collections. The
			// others, such as attachments, need only be valid JSON, as
			// Outline parses every JSON file of the zip.
			if strings.Contains(n.PathInZip, "/") {
				if err := json.Unmarshal(data, new(json.RawMessage)); err != nil {
					return fmt.Errorf("Could not parse %s. %s", n.Name, err)
				}
				return nil
			}
			var c jsonCollection
			if err := json.Unmarshal(data, &c); err != nil {
				return fmt.Errorf("Could not parse %s. %s", n.Name, err)
			}
			parsed[n.PathInZip] = c
			return nil
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	if len(tree.Children) == 0 {
		return nil, importError("Could not find valid content in zip file")
	}

	var (
		manifest      []manifestItem
		attachmentIDs = map[string]string{}
		exports       []jsonCollection
	)
	for _, n := range tree.Children {
		if len(n.Children) > 0 || n.Name == "metadata.json" || strings.ToLower(path.Ext(n.Name)) != ".json" {
			continue
		}
		c, ok := parsed[n.PathInZip]
		if !ok {
			continue
		}
		exports = append(exports, c)
		for _, a := range c.Attachments {
			if attachmentIDs[a.ID] != "" {
				continue
			}
			if strings.Contains(a.Key, "..") {
				return nil, fmt.Errorf("Invalid attachment path: %s", a.Key)
			}
			id := uuid.NewString()
			attachmentIDs[a.ID] = id
			manifest = append(manifest, manifestItem{
				ID: id, ExternalID: a.ID, Name: a.Name,
				MimeType: cmp.Or(a.ContentType, "application/octet-stream"), PathInZip: a.Key,
			})
		}
	}

	// The import's root nodes are its placeholder, which a retried
	// bootstrap keeps, and the collections found.
	roots, err := rootItems(run.Import)
	if err != nil {
		return nil, err
	}
	placeholder := roots[0]
	newRoots := []RootItem{placeholder}
	for _, c := range exports {
		newRoots = append(newRoots, RootItem{ExternalID: c.Collection.ID, Permission: placeholder.Permission})
	}
	if err := saveBootstrap(run, newRoots, archiveScratch{StorageKey: scratch.StorageKey, Manifest: manifest}); err != nil {
		return nil, err
	}

	// The collections are items of the bootstrap task, the first, so that
	// they are saved before the documents in them.
	var items []TaskItem
	if err := run.Items(&items); err != nil {
		return nil, err
	}
	input := []json.RawMessage{mustJSON(items[0])}
	out := &Processed{}
	for _, c := range exports {
		data := orEmptyDoc(c.Collection.Data)
		input = append(input, mustJSON(jsonPageItem{
			TaskItem: TaskItem{ExternalID: c.Collection.ID}, Title: c.Collection.Name, URLID: c.Collection.URLID,
			Icon: c.Collection.Icon, Color: c.Collection.Color, Data: data,
		}))
		rewritten, err := rewriteAttachmentReferences(data, attachmentIDs)
		if err != nil {
			return nil, err
		}
		out.Output = append(out.Output, Output{
			ExternalID: c.Collection.ID, Title: c.Collection.Name, URLID: c.Collection.URLID,
			Icon: c.Collection.Icon, Color: c.Collection.Color, Content: rewritten,
		})

		// Each top document carries its descendants, which the tasks of
		// the next depth read, so that parents are saved first.
		out.Children = append(out.Children, encodeAll(jsonTree(c))...)
	}
	out.Input = input
	return out, nil
}

// jsonTree is buildCollection with toPageInput: the collection's documents
// as a tree, in the order of its documentStructure, or of the export when
// it has none.
func jsonTree(c jsonCollection) []jsonPageItem {
	byID := map[string]jsonDocument{}
	for _, d := range c.Documents {
		byID[d.ID] = d
	}
	page := func(d jsonDocument, parentID string) jsonPageItem {
		return jsonPageItem{
			TaskItem:       TaskItem{ExternalID: d.ID, ParentExternalID: cmp.Or(parentID, d.ParentDocumentID), RootExternalID: c.Collection.ID},
			Title:          d.Title,
			URLID:          d.URLID,
			Icon:           cmp.Or(d.Icon, d.Emoji),
			Color:          d.Color,
			Data:           d.Data,
			CreatedByID:    d.CreatedByID,
			CreatedByName:  d.CreatedByName,
			CreatedByEmail: d.CreatedByEmail,
			CreatedAt:      d.CreatedAt,
			UpdatedAt:      d.UpdatedAt,
			PublishedAt:    d.PublishedAt,
		}
	}
	if len(c.Collection.DocumentStructure) > 0 {
		var walk func(nodes []jsonNavNode, parentID string) []jsonPageItem
		walk = func(nodes []jsonNavNode, parentID string) []jsonPageItem {
			var out []jsonPageItem
			for _, n := range nodes {
				d, ok := byID[n.ID]
				if !ok {
					continue
				}
				p := page(d, parentID)
				p.Children = encodeAll(walk(n.Children, d.ID))
				out = append(out, p)
			}
			return out
		}
		return walk(c.Collection.DocumentStructure, "")
	}
	byParent := map[string][]jsonDocument{}
	for _, d := range c.Documents {
		byParent[d.ParentDocumentID] = append(byParent[d.ParentDocumentID], d)
	}
	var walk func(parentID string) []jsonPageItem
	walk = func(parentID string) []jsonPageItem {
		var out []jsonPageItem
		for _, d := range byParent[parentID] {
			p := page(d, parentID)
			p.Children = encodeAll(walk(d.ID))
			out = append(out, p)
		}
		return out
	}
	return walk("")
}

// jsonPage is JSONAPIImportTask.processPage: each document of the task is
// output with its attachments' new ids, and its children are the next
// tasks.
func jsonPage(_ context.Context, run *Run) (*Processed, error) {
	scratch, err := scratchOf[archiveScratch](run.Import)
	if err != nil {
		return nil, err
	}
	attachmentIDs := map[string]string{}
	for _, m := range scratch.Manifest {
		attachmentIDs[m.ExternalID] = m.ID
	}
	var items []jsonPageItem
	if err := run.Items(&items); err != nil {
		return nil, err
	}
	out := &Processed{}
	for _, item := range items {
		rewritten, err := rewriteAttachmentReferences(orEmptyDoc(item.Data), attachmentIDs)
		if err != nil {
			return nil, err
		}
		out.Output = append(out.Output, Output{
			ExternalID: item.ExternalID, Title: item.Title, URLID: item.URLID, Icon: item.Icon, Color: item.Color,
			Author: item.CreatedByName, CreatedByID: item.CreatedByID, CreatedByEmail: item.CreatedByEmail,
			CreatedAt: parseTime(item.CreatedAt), UpdatedAt: parseTime(item.UpdatedAt), PublishedAt: parseTime(item.PublishedAt),
			Content: rewritten,
		})
		out.Children = append(out.Children, item.Children...)
	}
	return out, nil
}

// saveBootstrap sets the import's root nodes and scratch, as a bootstrap
// found them. The import is read again, as a save writes every field: a
// cancel or a delete committed while the zip was read is kept.
func saveBootstrap(run *Run, roots []RootItem, scratch any) error {
	run.Import.Set("input", roots)
	run.Import.Set("scratch", scratch)
	return run.App.RunInTransaction(func(tx core.App) error {
		imp, err := records.FindByPk(tx, Collection, run.Import.Id, true)
		if err != nil || imp == nil {
			return err
		}
		imp.Set("input", roots)
		imp.Set("scratch", scratch)
		return tx.Save(imp)
	})
}

// createManifestAttachments creates the attachments of the scratch's
// manifest from the files of its zip, as the archive importers'
// onAllTasksCompleted do. Files missing from the zip are logged.
func createManifestAttachments(ctx context.Context, run *Run, scratch archiveScratch, kind string) error {
	storageKey, manifest := scratch.StorageKey, scratch.Manifest
	if storageKey == "" || len(manifest) == 0 {
		return nil
	}
	actor, err := run.Creator()
	if err != nil {
		return err
	}
	byPath := map[string]manifestItem{}
	for _, m := range manifest {
		byPath[m.PathInZip] = m
	}
	seen := map[string]bool{}
	limits := zipLimits{MaxEntries: maxZipEntries, MaxTotalSize: run.Deps.Files.MaxUploadSize(files.PresetWorkspaceImport)}
	maxSize := run.Deps.Files.MaxUploadSize(files.PresetDocumentAttachment)
	err = withStoredFile(ctx, run.Deps.Storage, storageKey, func(zipPath string) error {
		return walkZip(zipPath, limits, func(e *zipEntry) error {
			if e.IsDir {
				return nil
			}
			item, ok := byPath[normalizeZipPath(e.Name)]
			if !ok {
				return nil
			}
			seen[item.PathInZip] = true
			data, err := e.Read(maxSize)
			if err != nil {
				return err
			}
			_, err = run.Files.Create(actor, files.ImportAttachment{ID: item.ID, Name: item.Name, ContentType: item.MimeType, Content: data})
			return err
		})
	})
	if err != nil {
		return err
	}
	for _, m := range manifest {
		if !seen[m.PathInZip] {
			run.App.Logger().Warn(kind + " import attachment missing in zip, skipping: " + m.PathInZip)
		}
	}
	return nil
}

// redirectURL matches the links to attachments that content holds.
var redirectURL = regexp.MustCompile(`/api/attachments\.redirect\?id=([^&"'\s)]+)`)

// rewriteAttachmentReferences points the content's attachments, images
// and videos at the new attachments of the export's, by their external
// ids. Unknown ids are left as they are.
func rewriteAttachmentReferences(data content.Data, ids map[string]string) (content.Data, error) {
	if len(ids) == 0 {
		return data, nil
	}
	rewrite := func(link string) string {
		return redirectURL.ReplaceAllStringFunc(link, func(m string) string {
			if id, ok := ids[redirectURL.FindStringSubmatch(m)[1]]; ok {
				return files.RedirectURL(id)
			}
			return m
		})
	}
	return content.Apply(data, func(n map[string]any) {
		attrs, _ := n["attrs"].(map[string]any)
		if attrs == nil {
			return
		}
		switch n["type"] {
		case "attachment":
			href, _ := attrs["href"].(string)
			if href != "" {
				attrs["href"] = rewrite(href)
			}

			// The id follows the link, so that the size of the new
			// attachment is found by it.
			if id, ok := attrs["id"].(string); ok && ids[id] != "" {
				attrs["id"] = ids[id]
			} else if m := redirectURL.FindStringSubmatch(href); m != nil && ids[m[1]] != "" {
				attrs["id"] = ids[m[1]]
			}
		case "image", "video":
			if src, _ := attrs["src"].(string); src != "" {
				attrs["src"] = rewrite(src)
			}
		}
	})
}

// parseTime parses an exported date, or returns nil.
func parseTime(s string) *time.Time {
	if s == "" {
		return nil
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return nil
	}
	return &t
}

// encodeAll encodes each of the items.
func encodeAll[T any](items []T) []json.RawMessage {
	out := make([]json.RawMessage, 0, len(items))
	for _, item := range items {
		out = append(out, mustJSON(item))
	}
	return out
}

// mustJSON encodes a value that always encodes.
func mustJSON(v any) json.RawMessage {
	data, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return data
}
