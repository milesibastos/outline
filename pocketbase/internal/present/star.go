package present

import (
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/repo"
)

// Star is presentStar (server/presenters/star.ts).
func Star(s *repo.Star) map[string]any {
	return map[string]any{
		"id":           s.ID,
		"documentId":   Nullable(s.DocumentID),
		"collectionId": Nullable(s.CollectionID),
		"index":        Nullable(s.Index),
		"createdAt":    goTime(s.CreatedAt),
		"updatedAt":    goTime(s.UpdatedAt),
	}
}

// Pin is presentPin (server/presenters/pin.ts).
func Pin(p *repo.Pin) map[string]any {
	return map[string]any{
		"id":           p.ID,
		"documentId":   p.DocumentID,
		"collectionId": Nullable(p.CollectionID),
		"index":        Nullable(p.Index),
		"createdAt":    goTime(p.CreatedAt),
		"updatedAt":    goTime(p.UpdatedAt),
	}
}

func goTime(t time.Time) any {
	dt, _ := types.ParseDateTime(t)
	return Time(dt)
}
