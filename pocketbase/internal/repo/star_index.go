package repo

import (
	"context"
	"slices"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/list"

	"github.com/milesibastos/outline/pocketbase/internal/fractional"
)

// IndexStars is starIndexing (server/utils/indexing.ts): it gives the
// user's stars without an index one, after the star before them, with
// stars sorted by how recently their document was updated, and returns
// every star's index by id. Like Outline's silent save, the new indexes
// neither touch updatedAt nor write audit events.
func (s *Store) IndexStars(ctx context.Context, userID string) (map[string]string, error) {
	indexes := map[string]string{}
	err := s.InTx(func(tx *Store) error {
		stars, err := tx.Stars().ListByUser(ctx, userID, Page{})
		if err != nil {
			return err
		}
		var documentIDs []string
		for _, star := range stars {
			if star.DocumentID != "" {
				documentIDs = append(documentIDs, star.DocumentID)
			}
		}
		// Document.unsafeFindAll keeps the default scope and is paranoid, so
		// deleted documents, drafts, templates and trial imports are not
		// ranked.
		var recent []string
		if len(documentIDs) > 0 {
			err = tx.app.DB().Select("id").From("documents").
				Where(dbx.And(
					dbx.In("id", list.ToInterfaceSlice(documentIDs)...),
					dbx.HashExp{"deletedAt": ""},
					dbx.NewExp("[[publishedAt]] != ''"),
					dbx.NewExp("[[template]] = 0"),
					dbx.NewExp("json_extract([[sourceMetadata]], '$.trial') IS NULL"),
				)).
				OrderBy("updatedAt DESC").Column(&recent)
			if err != nil {
				return err
			}
		}

		// Stars of collections, and of documents left out above, sort first
		// (findIndex returns -1), as in Outline.
		rank := make(map[string]int, len(recent))
		for i, id := range recent {
			rank[id] = i + 1
		}
		slices.SortStableFunc(stars, func(a, b *Star) int {
			return rank[a.DocumentID] - rank[b.DocumentID]
		})

		previous := ""
		for _, star := range stars {
			if star.Index == "" {
				if star.Index, err = fractional.Between(previous, ""); err != nil {
					return err
				}
				_, err = tx.app.DB().Update("stars", dbx.Params{"index": star.Index}, dbx.HashExp{"id": star.ID}).Execute()
				if err != nil {
					return err
				}
			}
			previous = star.Index
			indexes[star.ID] = star.Index
		}
		return nil
	})
	return indexes, err
}
