package collab

import (
	"encoding/json"
	"slices"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/kv"
)

// This file ports the collaborator attribution that Outline keeps in a Redis
// sorted set per document (Document.getCollaboratorKey): every user who
// edits the document is scored with an increasing sequence. A collaborative
// save records the sequence of its last edit, and the revision made from it
// takes the users up to that sequence and consumes them, so edits made
// after the save stay pending for the next revision.
//
// The set is a JSON value in _kv, read and written with the app it is
// given, which must be a transaction so that two writers do not lose each
// other's edits (the server has one write connection): the
// collaboration store records it in the save's transaction, and the
// revisions processor consumes it in the transaction that creates the
// revision.

// attributionTTL is how long the set lives after its last write, as in
// PersistenceExtension.
const attributionTTL = 24 * time.Hour

// collaborator is a member of the set and its score.
type collaborator struct {
	UserID   string `json:"userId"`
	Sequence int64  `json:"sequence"`
}

// collaboratorKey is Document.getCollaboratorKey.
func collaboratorKey(documentID string) string { return "collaborators:v2:" + documentID }

// readCollaborators returns the set, ordered by sequence.
func readCollaborators(store *kv.Store, documentID string) ([]collaborator, error) {
	raw, ok, err := store.Get(collaboratorKey(documentID))
	if err != nil || !ok {
		return nil, err
	}
	var set []collaborator
	if err := json.Unmarshal([]byte(raw), &set); err != nil {
		return nil, err
	}
	return set, nil
}

func writeCollaborators(store *kv.Store, documentID string, set []collaborator) error {
	if len(set) == 0 {
		return store.Delete(collaboratorKey(documentID))
	}
	raw, err := json.Marshal(set)
	if err != nil {
		return err
	}
	return store.Set(collaboratorKey(documentID), string(raw), attributionTTL)
}

// TrackCollaborators records that the users edited the document, in this
// order, like zaddWithSequence for each: a user's sequence is the current
// time in microseconds, or one more than the latest when that is not
// higher. It returns the latest sequence, which is that of an earlier edit
// when userIDs is empty (zlatestWithSequence), and 0 when there is none.
// Empty ids are not users and are skipped.
func TrackCollaborators(app core.App, documentID string, userIDs []string) (int64, error) {
	userIDs = slices.DeleteFunc(slices.Clone(userIDs), func(id string) bool { return id == "" })
	store := kv.New(app)
	set, err := readCollaborators(store, documentID)
	if err != nil {
		return 0, err
	}
	var latest int64
	if len(set) > 0 {
		latest = set[len(set)-1].Sequence
	}
	if len(userIDs) == 0 {
		return latest, nil
	}
	for _, id := range userIDs {
		latest = max(time.Now().UnixMicro(), latest+1)
		set = slices.DeleteFunc(set, func(c collaborator) bool { return c.UserID == id })
		set = append(set, collaborator{UserID: id, Sequence: latest})
	}
	return latest, writeCollaborators(store, documentID, set)
}

// Collaborators returns the users who edited the document up to the
// sequence, in edit order (ZRANGEBYSCORE -inf sequence).
func Collaborators(app core.App, documentID string, sequence int64) ([]string, error) {
	set, err := readCollaborators(kv.New(app), documentID)
	if err != nil {
		return nil, err
	}
	taken, _ := split(set, sequence)
	return taken, nil
}

// TakeCollaborators is Collaborators, and it removes those users once a
// revision holds their edits (ZREMRANGEBYSCORE -inf sequence). A later edit
// by the same user has a higher sequence and stays.
func TakeCollaborators(app core.App, documentID string, sequence int64) ([]string, error) {
	store := kv.New(app)
	set, err := readCollaborators(store, documentID)
	if err != nil {
		return nil, err
	}
	taken, kept := split(set, sequence)
	if len(taken) == 0 {
		return taken, nil
	}
	return taken, writeCollaborators(store, documentID, kept)
}

// split returns the users up to the sequence, in order, and the rest of the
// set.
func split(set []collaborator, sequence int64) (taken []string, kept []collaborator) {
	taken = []string{}
	for _, c := range set {
		if c.Sequence <= sequence {
			taken = append(taken, c.UserID)
		} else {
			kept = append(kept, c)
		}
	}
	return taken, kept
}
