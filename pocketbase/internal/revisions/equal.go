package revisions

import (
	"bytes"
	"reflect"

	"github.com/milesibastos/outline/pocketbase/internal/content"
)

// contentEqual is DocumentHelper.isContentEqual: whether two ProseMirror
// documents are the same, ignoring marks of the given types. Removing a mark
// can leave neighbouring text nodes with the same marks, which ProseMirror
// joins when it builds the node (Fragment.fromArray), so they are joined
// here before comparing.
func contentEqual(a, b content.Data, ignoreMarks ...string) (bool, error) {
	if bytes.Equal(a, b) {
		return true, nil
	}
	x, err := canonical(a, ignoreMarks)
	if err != nil {
		return false, err
	}
	y, err := canonical(b, ignoreMarks)
	return bytes.Equal(x, y), err
}

// canonical re-encodes content with sorted keys, without the ignored marks.
func canonical(data content.Data, ignoreMarks []string) (content.Data, error) {
	if len(ignoreMarks) == 0 {
		return content.Apply(data)
	}

	// Apply rewrites parents before their children, so the marks go first.
	data, err := content.Apply(data, content.RemoveMarks(ignoreMarks...))
	if err != nil {
		return nil, err
	}
	return content.Apply(data, joinText)
}

// joinText joins a node's adjacent text children that have the same marks.
func joinText(n map[string]any) {
	children, ok := n["content"].([]any)
	if !ok {
		return
	}
	var joined []any
	for _, c := range children {
		child, _ := c.(map[string]any)
		if last := len(joined) - 1; last >= 0 && child["type"] == "text" {
			if prev, _ := joined[last].(map[string]any); prev["type"] == "text" && reflect.DeepEqual(prev["marks"], child["marks"]) {
				a, _ := prev["text"].(string)
				b, _ := child["text"].(string)
				prev["text"] = a + b
				continue
			}
		}
		joined = append(joined, c)
	}
	n["content"] = joined
}
