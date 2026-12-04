package shares

import (
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

// The API's JSON encoder writes a nil slice as [], so shares.info cannot
// tell a nil structure from an empty one: structure is checked directly.
func TestStructureOfACollectionWithoutOne(t *testing.T) {
	col := core.NewBaseCollection("collections")
	col.Fields.Add(&core.JSONField{Name: "documentStructure"})
	for _, raw := range []string{"null", ""} {
		c := core.NewRecord(col)
		c.Load(map[string]any{"documentStructure": raw})
		if nodes := structure(c); nodes == nil || len(nodes) != 0 {
			t.Fatalf("%q: structure = %#v, want empty", raw, nodes)
		}
		if tree := collectionTree(c); tree.Children == nil {
			t.Fatalf("%q: the collection tree's children are nil", raw)
		}
	}
}
