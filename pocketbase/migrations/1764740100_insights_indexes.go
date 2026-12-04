package migrations

import m "ganigeorgiev.com/pocketbase/pocketbase/migrations"

// Indexes for RollupDocumentInsightsTask and
// RollupWeeklyDocumentInsightsTask, which count each day's views and
// reactions: without them every rollup reads all view events and all
// reactions.
func init() {
	m.Register(indexMigration([]index{
		{"events", "events_name_created_at", "`name`, `createdAt`", ""},
		{"reactions", "reactions_created_at", "`createdAt`", ""},
	}))
}
