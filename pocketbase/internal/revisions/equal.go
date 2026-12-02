package revisions

import (
	"encoding/json"
	"reflect"
	"slices"

	"github.com/milesibastos/outline/pocketbase/internal/content"
)

// contentEqual is DocumentHelper.isContentEqual: whether two ProseMirror
// documents are the same, ignoring marks of the given types. Removing a mark
// can leave neighbouring text nodes with the same marks, which ProseMirror
// joins when it builds the node (Fragment.fromArray), so they are joined
// here before comparing.
func contentEqual(a, b content.Data, ignoreMarks ...string) (bool, error) {
	var x, y any
	if err := json.Unmarshal(a, &x); err != nil {
		return false, err
	}
	if err := json.Unmarshal(b, &y); err != nil {
		return false, err
	}
	if reflect.DeepEqual(x, y) || len(ignoreMarks) == 0 {
		return reflect.DeepEqual(x, y), nil
	}
	return reflect.DeepEqual(normalize(x, ignoreMarks), normalize(y, ignoreMarks)), nil
}

// normalize returns the node without the ignored marks, with adjacent text
// nodes of the same marks joined.
func normalize(v any, ignoreMarks []string) any {
	node, ok := v.(map[string]any)
	if !ok {
		return v
	}
	out := make(map[string]any, len(node))
	for k, val := range node {
		out[k] = val
	}
	if marks, ok := node["marks"].([]any); ok {
		kept := slices.DeleteFunc(slices.Clone(marks), func(m any) bool {
			mark, _ := m.(map[string]any)
			t, _ := mark["type"].(string)
			return slices.Contains(ignoreMarks, t)
		})
		if len(kept) == 0 {
			delete(out, "marks")
		} else {
			out["marks"] = kept
		}
	}
	children, ok := node["content"].([]any)
	if !ok {
		return out
	}
	var joined []any
	for _, c := range children {
		nc := normalize(c, ignoreMarks)
		child, _ := nc.(map[string]any)
		if n := len(joined); n > 0 && child["type"] == "text" {
			if prev, _ := joined[n-1].(map[string]any); prev["type"] == "text" && reflect.DeepEqual(prev["marks"], child["marks"]) {
				a, _ := prev["text"].(string)
				b, _ := child["text"].(string)
				prev["text"] = a + b
				continue
			}
		}
		joined = append(joined, nc)
	}
	out["content"] = joined
	return out
}
