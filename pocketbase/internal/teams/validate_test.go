package teams

import (
	"testing"

	"github.com/milesibastos/outline/pocketbase/internal/policy"
)

// teams.update validates every preference the presenter returns, and no
// other.
func TestPreferenceKindsMatchTeamPreferences(t *testing.T) {
	if len(preferenceKinds) != len(policy.TeamPreferences) {
		t.Fatalf("%d preference kinds for %d preferences", len(preferenceKinds), len(policy.TeamPreferences))
	}
	for _, key := range policy.TeamPreferences {
		if _, ok := preferenceKinds[key]; !ok {
			t.Errorf("no kind for preference %q", key)
		}
	}
}
