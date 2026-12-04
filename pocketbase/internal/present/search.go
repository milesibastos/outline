package present

import "ganigeorgiev.com/pocketbase/pocketbase/core"

// SearchQuery is presentSearchQuery. A score of 0 is stored for a query
// nobody rated (null in Postgres, "neutral" in the model) and renders as
// null.
func SearchQuery(s *core.Record) map[string]any {
	var score any
	if v := s.GetFloat("score"); v != 0 {
		score = v
	}
	return map[string]any{
		"id":        s.Id,
		"query":     s.GetString("query"),
		"source":    s.GetString("source"),
		"createdAt": Time(s.GetDateTime("createdAt")),
		"answer":    Nullable(s.GetString("answer")),
		"score":     score,
	}
}
