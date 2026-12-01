package present

import (
	"encoding/json"

	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

// TaskSummary counts the checklist items of a document.
type TaskSummary struct {
	Completed int `json:"completed"`
	Total     int `json:"total"`
}

type pmNode struct {
	Type    string         `json:"type"`
	Attrs   map[string]any `json:"attrs"`
	Content []pmNode       `json:"content"`
}

// Tasks is ProsemirrorHelper.getTasksSummary: the items of every checkbox
// list, and how many are checked.
func Tasks(data content.Data) TaskSummary {
	var doc pmNode
	var sum TaskSummary
	if json.Unmarshal(data, &doc) != nil {
		return sum
	}
	var walk func(pmNode)
	walk = func(n pmNode) {
		if n.Type == "checkbox_list" {
			for _, item := range n.Content {
				sum.Total++
				if checked, _ := item.Attrs["checked"].(bool); checked {
					sum.Completed++
				}
			}
		}
		for _, c := range n.Content {
			walk(c)
		}
	}
	walk(doc)
	return sum
}

func documentPath(d *core.Record) string {
	return urls.DocumentPath(d.GetString("title"), d.GetString("urlId"))
}

func collectionPath(c *core.Record) string {
	return urls.CollectionPath(c.GetString("name"), c.GetString("urlId"))
}
