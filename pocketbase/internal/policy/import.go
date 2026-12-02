package policy

import (
	"slices"

	"github.com/pocketbase/pocketbase/core"
)

// This file ports server/policies/import.ts.

// Import states (ImportState in shared/types/fileOperations.ts).
const (
	ImportCreated    = "created"
	ImportInProgress = "in_progress"
	ImportProcessed  = "processed"
	ImportCompleted  = "completed"
	ImportErrored    = "errored"
	ImportCanceled   = "canceled"
)

var (
	// ImportActiveStates are Import.activeStates: an import in one of them
	// is still running and can be canceled.
	ImportActiveStates = []string{ImportCreated, ImportInProgress, ImportProcessed}

	// ImportTerminalStates are Import.terminalStates: an import in one of
	// them has stopped and will not change again.
	ImportTerminalStates = []string{ImportCompleted, ImportErrored, ImportCanceled}
)

// ImportActions are the abilities on an import, in the order Outline
// registers them.
var ImportActions = []string{"read", "delete", "cancel"}

// CanImport reports whether the actor may take the action on the import.
// Imports are read by the workspace's admins; a finished import can be
// deleted, and a running one canceled by the admin who started it.
func CanImport(a *Actor, action string, imp *core.Record) bool {
	read := a.isTeamAdmin(imp)
	state := imp.GetString("state")
	switch action {
	case "read":
		return read
	case "delete":
		return read && slices.Contains(ImportTerminalStates, state)
	case "cancel":
		return read && imp.GetString("createdById") == a.ID() && slices.Contains(ImportActiveStates, state)
	}
	return false
}

// ImportPolicies serializes the actor's abilities on each import.
func ImportPolicies(a *Actor, imports []*core.Record) []Policy {
	out := make([]Policy, len(imports))
	for i, rec := range imports {
		abilities := make(map[string]Ability, len(ImportActions))
		for _, action := range ImportActions {
			abilities[action] = CanImport(a, action, rec)
		}
		out[i] = Policy{ID: rec.Id, Abilities: abilities}
	}
	return out
}
