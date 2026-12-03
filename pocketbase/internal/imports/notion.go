package imports

// This file is the Notion importer: NotionImportsProcessor and
// NotionAPIImportTask (plugins/notion/server), which read a connected
// Notion workspace through its API.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/integrations"
	"github.com/milesibastos/outline/pocketbase/internal/notion"
	"github.com/milesibastos/outline/pocketbase/records"
)

// notionAPI is what the importer reads from Notion, which tests fake.
type notionAPI interface {
	FetchRootPages(ctx context.Context) ([]notion.Page, error)
	FetchPage(ctx context.Context, id string, titleMaxLength int) (*notion.PageContent, error)
	FetchDatabase(ctx context.Context, id string, titleMaxLength int) (*notion.DatabaseContent, error)
}

// notionTaskItem is NotionImportTaskInputItemSchema.
type notionTaskItem struct {
	TaskItem
	Type string `json:"type"`

	// AncestorExternalIDs are the pages above this page, from the root down.
	AncestorExternalIDs []string `json:"ancestorExternalIds,omitempty"`
}

// notionSkippableErrors are the errors of pages and databases that the
// API cannot read, which the import leaves out.
var notionSkippableErrors = []string{
	"Database retrievals do not support linked databases",
	"does not contain any data sources accessible by this API bot",
	"Databases with multiple data sources are not supported in this API version",
}

type notionImporter struct {
	// client returns the client of the import's workspace.
	client func(run *Run, token string) notionAPI
}

// NotionImporter is the Notion importer, or nil when the plugin is off.
func NotionImporter(cfg notion.Config) *Importer {
	if !cfg.Enabled() {
		return nil
	}
	n := &notionImporter{client: func(run *Run, token string) notionAPI {
		c := cfg
		c.Logger = run.App.Logger()
		return c.NewClient(token)
	}}
	return n.importer()
}

func (n *notionImporter) importer() *Importer {
	return &Importer{
		Service: notion.Service, Processor: "NotionImportsProcessor", Task: "NotionAPIImportTask",
		UploadPerPage: true, TasksInput: n.tasksInput, ProcessPage: n.processPage,
	}
}

// connect returns the client of the import's integration.
func (n *notionImporter) connect(run *Run) (notionAPI, error) {
	id := run.Import.GetString("integrationId")
	if id == "" {
		return nil, errors.New("Notion import is missing integrationId")
	}
	// A deleted integration's token is not used, as Integration is paranoid.
	integration, err := records.FindByPk(run.App, integrations.Collection, id, false)
	if err != nil {
		return nil, err
	}
	if integration == nil {
		return nil, errors.New("Notion import's integration was not found")
	}
	authn, err := integrations.IntegrationAuthentication(run.App, run.Deps.SecretKey, integration)
	if err != nil {
		return nil, err
	}
	if authn == nil {
		return nil, errors.New("Notion integration has no authentication")
	}
	return n.client(run, authn.Token), nil
}

// tasksInput is NotionImportsProcessor.buildTasksInput: every page and
// database at the top of the workspace is a root of the import, with the
// permission the app sent for all of them.
func (n *notionImporter) tasksInput(ctx context.Context, run *Run) ([]json.RawMessage, error) {
	client, err := n.connect(run)
	if err != nil {
		return nil, err
	}
	roots, err := rootItems(run.Import)
	if err != nil {
		return nil, err
	}
	pages, err := client.FetchRootPages(ctx)
	if err != nil {
		return nil, err
	}
	input := make([]map[string]any, len(pages))
	items := make([]json.RawMessage, len(pages))
	for i, page := range pages {
		input[i] = map[string]any{"type": page.Type, "externalId": page.ID}
		if roots[0].Permission != "" {
			input[i]["permission"] = roots[0].Permission
		}
		if items[i], err = json.Marshal(notionItem(page.ID, page.Type)); err != nil {
			return nil, err
		}
	}
	run.Import.Set("input", input)
	return items, nil
}

func notionItem(id, typ string) notionTaskItem {
	return notionTaskItem{TaskItem: TaskItem{ExternalID: id}, Type: typ}
}

// processPage is NotionAPIImportTask.processPage: the task's pages and
// databases are read together, and the pages they hold are queued for
// the next tasks, except their own ancestors, which would be read forever.
func (n *notionImporter) processPage(ctx context.Context, run *Run) (*Processed, error) {
	client, err := n.connect(run)
	if err != nil {
		return nil, err
	}
	conv, ok := run.Deps.Content.(content.Notion)
	if !ok {
		return nil, errors.New("the content converter cannot convert Notion pages")
	}
	var items []notionTaskItem
	if err := run.Items(&items); err != nil {
		return nil, err
	}

	// Every page settles before the task fails, so no request outlives it.
	outputs := make([]*Output, len(items))
	children := make([][]notionTaskItem, len(items))
	errs := make([]error, len(items))
	var wg sync.WaitGroup
	for i, item := range items {
		wg.Go(func() { outputs[i], children[i], errs[i] = n.parsePage(ctx, run, client, conv, item) })
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}

	out := &Processed{Output: []Output{}}
	for i, item := range items {
		// Pages and databases that could not be read are left out.
		if outputs[i] == nil {
			continue
		}
		out.Output = append(out.Output, *outputs[i])
		ancestors := append(slices.Clone(item.AncestorExternalIDs), item.ExternalID)
		root := cmp.Or(item.root(), item.ExternalID)
		seen := map[string]bool{}
		for _, child := range children[i] {
			if seen[child.ExternalID] {
				continue
			}
			seen[child.ExternalID] = true
			if slices.Contains(ancestors, child.ExternalID) {
				run.App.Logger().Warn(fmt.Sprintf("Skipping Notion page %s - it is an ancestor of %s", child.ExternalID, item.ExternalID), "importId", run.Import.Id)
				continue
			}
			child.ParentExternalID, child.RootExternalID, child.AncestorExternalIDs = item.ExternalID, root, ancestors
			raw, err := json.Marshal(child)
			if err != nil {
				return nil, err
			}
			out.Children = append(out.Children, raw)
		}
	}
	return out, nil
}

// parsePage is parsePage: the page or database read, and the pages it
// holds. A database becomes an empty page holding the database's pages.
// A page or database that cannot be read has no output.
func (n *notionImporter) parsePage(ctx context.Context, run *Run, client notionAPI, conv content.Notion, item notionTaskItem) (*Output, []notionTaskItem, error) {
	// A root page becomes a collection or a root document.
	titleMaxLength := notion.MaxDocumentTitleLength
	if item.ExternalID == cmp.Or(item.root(), item.ExternalID) {
		titleMaxLength = notion.MaxCollectionNameLength
	}
	if item.Type == notion.TypeDatabase {
		db, err := client.FetchDatabase(ctx, item.ExternalID, titleMaxLength)
		if err != nil {
			return nil, nil, n.skip(run, item, err)
		}
		var children []notionTaskItem
		for _, page := range db.Pages {
			children = append(children, notionItem(page.ID, page.Type))
		}
		return notionOutput(item, &db.PageInfo, content.Empty), children, nil
	}
	page, err := client.FetchPage(ctx, item.ExternalID, titleMaxLength)
	if err != nil {
		return nil, nil, n.skip(run, item, err)
	}
	data, err := conv.NotionToProsemirror(ctx, page.Blocks)
	if err != nil {
		return nil, nil, err
	}
	return notionOutput(item, &page.PageInfo, data), childPages(page.Blocks), nil
}

func notionOutput(item notionTaskItem, info *notion.PageInfo, data content.Data) *Output {
	return &Output{
		ExternalID: item.ExternalID, Title: info.Title, Icon: info.Emoji, Content: data,
		Author: info.Author, CreatedAt: info.CreatedAt, UpdatedAt: info.UpdatedAt,
	}
}

// skip returns nil for an error of a page or database the API cannot
// read, which is logged and left out, and err otherwise.
func (n *notionImporter) skip(run *Run, item notionTaskItem, err error) error {
	var apiErr *notion.APIError
	if !errors.As(err, &apiErr) {
		return err
	}
	kind := "page"
	if item.Type == notion.TypeDatabase {
		kind = "database"
	}
	if notion.IsCode(err, notion.CodeObjectNotFound, notion.CodeUnauthorized) || slices.ContainsFunc(notionSkippableErrors, func(msg string) bool {
		return strings.Contains(apiErr.Message, msg)
	}) {
		run.App.Logger().Warn(fmt.Sprintf("Skipping Notion %s %s - Error code: %s - %s", kind, item.ExternalID, apiErr.Code, apiErr.Message))
		return nil
	}

	// The client retried the rate limit until it gave up.
	if apiErr.Code == notion.CodeRateLimited {
		run.App.Logger().Error(fmt.Sprintf("Rate limit exceeded for Notion API when processing %s %s. Maximum retries reached.", kind, item.ExternalID), "error", err)
	}
	return err
}

// childTypes are the blocks that are other pages, by the type of page.
var childTypes = map[string]string{"child_page": notion.TypePage, "child_database": notion.TypeDatabase}

// childPages is parseChildPages: the pages and databases in the blocks,
// at any depth.
func childPages(blocks []notion.Block) []notionTaskItem {
	var out []notionTaskItem
	for _, block := range blocks {
		if typ, ok := childTypes[block.Type()]; ok {
			out = append(out, notionItem(block.ID(), typ))
		} else {
			out = append(out, childPages(block.Children())...)
		}
	}
	return out
}
