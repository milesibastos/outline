package mcp

import "time"

// SetDiffTimeout changes how long get_document_changes may spend on a diff
// until the test ends.
func SetDiffTimeout(t interface{ Cleanup(func()) }, d time.Duration) {
	before := diffTimeout
	diffTimeout = d
	t.Cleanup(func() { diffTimeout = before })
}
