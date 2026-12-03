package suggestions

import (
	"slices"
	"testing"
)

// TestNodeSearchCollectionsForUser ports the #searchCollectionsForUser
// cases of plugins/search-postgres/server/PostgresSearchProvider.test.ts
// through suggestions.mention, whose collections section it is.
func TestNodeSearchCollectionsForUser(t *testing.T) {
	t.Run("should return search results from collections", func(t *testing.T) {
		f := setup(t)
		user := f.user(t, "member", nil)
		c := f.collection(t, "Test Collection", user)
		f.collection(t, "Other Collection", user)
		if got := ids(f.mention(t, user, map[string]any{"query": "test"})["collections"]); !slices.Equal(got, []string{c.Id}) {
			t.Fatalf("collections = %v, want %s", got, c.Id)
		}
	})

	t.Run("should return all collections when no query provided", func(t *testing.T) {
		f := setup(t)
		user := f.user(t, "member", nil)
		alpha := f.collection(t, "Alpha", user)
		beta := f.collection(t, "Beta", user)
		if got := ids(f.mention(t, user, map[string]any{})["collections"]); !slices.Equal(got, []string{alpha.Id, beta.Id}) {
			t.Fatalf("collections = %v, want %s, %s", got, alpha.Id, beta.Id)
		}
	})
}
