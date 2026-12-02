package collab_test

import (
	"math"
	"slices"
	"testing"

	"github.com/milesibastos/outline/pocketbase/internal/collab"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// TestCollaboratorAttribution covers the sorted set of
// zaddWithSequence, zrangebyscore and zremrangebyscore that
// PersistenceExtension and RevisionsProcessor use.
func TestCollaboratorAttribution(t *testing.T) {
	app := testutil.App(t)
	const doc = "0b4f1c1e-0000-4000-8000-000000000001"
	pending := func(upTo int64) []string {
		t.Helper()
		ids, err := collab.Collaborators(app, doc, upTo)
		if err != nil {
			t.Fatal(err)
		}
		return ids
	}

	if seq, err := collab.TrackCollaborators(app, doc, nil); err != nil || seq != 0 || len(pending(math.MaxInt64)) != 0 {
		t.Fatalf("expected an empty set, got %d %v", seq, err)
	}
	first, err := collab.TrackCollaborators(app, doc, []string{"a", "b"})
	if err != nil {
		t.Fatal(err)
	}

	// Without editors, the latest sequence is the last edit's.
	if latest, _ := collab.TrackCollaborators(app, doc, nil); latest != first {
		t.Fatalf("latest %d, want %d", latest, first)
	}

	// Editing again moves a user after the others, with a higher sequence.
	// An empty id is not a user and is not recorded.
	second, _ := collab.TrackCollaborators(app, doc, []string{"a", ""})
	if second <= first {
		t.Fatalf("sequence did not increase: %d then %d", first, second)
	}
	if got := pending(math.MaxInt64); !slices.Equal(got, []string{"b", "a"}) {
		t.Fatalf("pending %v", got)
	}
	if got := pending(first); !slices.Equal(got, []string{"b"}) {
		t.Fatalf("pending up to the first save %v", got)
	}

	if taken, err := collab.TakeCollaborators(app, doc, first); err != nil || !slices.Equal(taken, []string{"b"}) {
		t.Fatalf("taken %v %v", taken, err)
	}
	if got := pending(math.MaxInt64); !slices.Equal(got, []string{"a"}) {
		t.Fatalf("after consuming %v", got)
	}
	if _, err := collab.TakeCollaborators(app, doc, second); err != nil {
		t.Fatal(err)
	}
	if got := pending(math.MaxInt64); len(got) != 0 {
		t.Fatalf("expected none pending, got %v", got)
	}
}
