package cleanup

import (
	"context"
	"fmt"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
)

// RunPruneTask runs the prune cron task called name as of now, with no
// limit.
func RunPruneTask(ctx context.Context, app core.App, name string, now time.Time) error {
	for _, t := range pruneTasks {
		if t.name == name {
			return t.run(ctx, app, now, 0)
		}
	}
	return fmt.Errorf("no prune task %q", name)
}

// DeleteOlderThan deletes up to limit rows of table (no limit when 0) whose
// date column is set and before cutoff, oldest first.
func DeleteOlderThan(ctx context.Context, app core.App, table, column string, cutoff types.DateTime, limit int) (int, error) {
	return deleteOlderThan(ctx, app, prune{table: table, column: column}, cutoff.String(), limit)
}

// PopularityDue reports whether a popularity run scheduled at at that starts
// at now does work.
func PopularityDue(c PopularityConfig, at, now time.Time) bool { return c.due(at, now) }

// Exported for tests.
var (
	OAuthClientLogoKey = oauthClientLogoKey
	DateTime           = dateTime
	RollupPeriod       = rollupPeriod

	// Destroying is held while a team is destroyed.
	Destroying = &destroying
	TeamBatch  = teamBatch
)
