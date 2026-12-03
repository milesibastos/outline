package documents

import (
	"encoding/json"
	"testing"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/filter"
)

// TestLegacyParamsToFilter ports the legacyParamsToFilter cases of
// server/models/helpers/Filters.test.ts that documents.search uses. The
// parentDocumentId cases are documents.list's, in list_node_test.go.
func TestLegacyParamsToFilter(t *testing.T) {
	const (
		u = "00000000-0000-4000-8000-000000000001"
		c = "00000000-0000-4000-8000-000000000002"
		d = "00000000-0000-4000-8000-000000000003"
	)
	for _, tc := range []struct {
		name, body, want string
	}{
		{"returns undefined when no legacy params are set", `{}`, `null`},
		{"returns a single leaf when only one legacy param is set", `{"userId":"` + u + `"}`,
			`{"field":"userId","operator":"eq","value":"` + u + `"}`},
		{"converts userId / documentId params to eq leaves", `{"userId":"` + u + `","documentId":"` + d + `"}`,
			`{"operator":"AND","filters":[{"field":"userId","operator":"eq","value":"` + u + `"},{"field":"documentId","operator":"eq","value":"` + d + `"}]}`},
		{"converts dateFilter to an updatedAt gte duration leaf", `{"dateFilter":"week"}`,
			`{"field":"updatedAt","operator":"gte","value":"-P1W"}`},
		{"converts a single statusFilter entry to its shape", `{"statusFilter":["archived"]}`,
			`{"field":"archivedAt","operator":"isNotNull"}`},
		{"converts multiple statusFilter entries to an OR of shapes", `{"statusFilter":["published","archived"]}`,
			`{"operator":"OR","filters":[{"operator":"AND","filters":[{"field":"archivedAt","operator":"isNull"},{"field":"publishedAt","operator":"isNotNull"}]},{"field":"archivedAt","operator":"isNotNull"}]}`},
		{"ANDs collectionId / dateFilter / statusFilter together", `{"collectionId":"` + c + `","dateFilter":"day","statusFilter":["archived"]}`,
			`{"operator":"AND","filters":[{"field":"collectionId","operator":"eq","value":"` + c + `"},{"field":"updatedAt","operator":"gte","value":"-P1D"},{"field":"archivedAt","operator":"isNotNull"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var b api.Body
			if err := json.Unmarshal([]byte(tc.body), &b); err != nil {
				t.Fatal(err)
			}
			leaves, err := legacySearchFilters(b)
			if err != nil {
				t.Fatal(err)
			}
			got, err := json.Marshal(filter.Combine(leaves))
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.want {
				t.Errorf("got  %s\nwant %s", got, tc.want)
			}
		})
	}
}
