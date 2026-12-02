package files

import "github.com/pocketbase/pocketbase/core"

// Present is presentAttachment (server/presenters/attachment.ts), for
// callers outside the attachments.* endpoints such as webhook payloads.
func Present(rec *core.Record) map[string]any { return present(rec) }
