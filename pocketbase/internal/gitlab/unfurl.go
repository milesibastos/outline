package gitlab

import (
	"encoding/json"
	"strings"

	"github.com/milesibastos/outline/pocketbase/internal/links"
	"github.com/milesibastos/outline/pocketbase/internal/present"
)

// issueUnfurl is GitLab.transformIssue, for issues and epics.
func issueUnfurl(i *issue) links.Unfurl {
	author := glUser{}
	if i.Author != nil {
		author = *i.Author
	}
	labels := make([]map[string]any, 0, len(i.Labels))
	for _, raw := range i.Labels {
		var name string
		if json.Unmarshal(raw, &name) == nil {
			labels = append(labels, map[string]any{"name": name, "color": defaultLabelColor})
			continue
		}
		var l struct {
			Name  string `json:"name"`
			Color string `json:"color"`
		}
		_ = json.Unmarshal(raw, &l)
		labels = append(labels, map[string]any{"name": l.Name, "color": l.Color})
	}
	return links.Unfurl{
		"type":        present.UnfurlTypeIssue,
		"url":         i.WebURL,
		"id":          "#" + itoa(i.IID),
		"title":       i.Title,
		"description": sanitizeMarkdown(i.Description),
		"author":      map[string]any{"name": author.Username, "avatarUrl": author.AvatarURL},
		"labels":      labels,
		"state":       map[string]any{"name": i.State, "color": colorForStatus(i.State, false)},
		"createdAt":   i.CreatedAt,
	}
}

// mergeRequestUnfurl is GitLab.transformMR.
func mergeRequestUnfurl(mr *mergeRequest) links.Unfurl {
	state := mr.State
	if mr.MergedAt != "" {
		state = "merged"
	}
	description := ""
	if d := sanitizeMarkdown(mr.Description); d != nil {
		description = *d
	}
	return links.Unfurl{
		"type":        present.UnfurlTypePR,
		"url":         mr.WebURL,
		"id":          "!" + itoa(mr.IID),
		"title":       mr.Title,
		"description": description,
		"author":      map[string]any{"name": mr.Author.Username, "avatarUrl": mr.Author.AvatarURL},
		"state":       map[string]any{"name": state, "color": colorForStatus(state, mr.Draft), "draft": mr.Draft},
		"createdAt":   mr.CreatedAt,
	}
}

// projectUnfurl is GitLab.transformProject. Without statistics the
// project has no progress.
func projectUnfurl(p *project, stats *issueStatistics) links.Unfurl {
	visibility := p.Visibility
	if visibility == "" {
		visibility = "private"
	}
	var lead any
	if p.Owner != nil {
		lead = map[string]any{"name": p.Owner.Name, "avatarUrl": p.Owner.AvatarURL}
	}
	labels := make([]map[string]any, len(p.Topics))
	for i, topic := range p.Topics {
		labels[i] = map[string]any{"name": topic, "color": defaultLabelColor}
	}
	u := links.Unfurl{
		"type":        present.UnfurlTypeProject,
		"url":         p.WebURL,
		"id":          itoa(p.ID),
		"name":        p.Name,
		"color":       colorForProject(p.ID),
		"description": sanitizeMarkdown(p.Description),
		"lead":        lead,
		"state":       map[string]any{"type": visibility, "name": strings.ToUpper(visibility[:1]) + visibility[1:], "color": colorForVisibility(visibility)},
		"labels":      labels,
		"createdAt":   p.CreatedAt,
		"targetDate":  nil,
	}
	if p.AvatarURL != "" {
		u["avatarUrl"] = p.AvatarURL
	}
	if stats != nil {
		counts := stats.Statistics.Counts
		progress := 0.0
		if total := counts.Opened + counts.Closed; total > 0 {
			progress = float64(counts.Closed) / float64(total)
		}
		u["progress"] = progress
	}
	return u
}
