package present

import (
	"testing"
	"time"
)

func TestTimeAgo(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	for d, want := range map[time.Duration]string{
		30 * time.Second:         "30 seconds ago",
		time.Minute:              "1 minute ago",
		90 * time.Minute:         "2 hours ago",
		36 * time.Hour:           "2 days ago",
		45 * 24 * time.Hour:      "2 months ago",
		358 * 24 * time.Hour:     "1 year ago",
		3 * 365 * 24 * time.Hour: "3 years ago",
		-2 * time.Hour:           "in 2 hours",
	} {
		if got := TimeAgo(now.Add(-d), now); got != want {
			t.Errorf("%v: got %q, want %q", d, got, want)
		}
	}
}
