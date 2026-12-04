package mail

import (
	"context"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

// Use makes m the app's mailer, as Register does.
func Use(app core.App, m *Mailer) { app.Store().Set(storeKey, m) }

// SendNow sends an email right away, as EmailTask does.
func (m *Mailer) SendNow(app core.App, t Template, notificationID string) error {
	return m.send(context.Background(), app, t, notificationID)
}

// SetPreviews makes m render document content with p, as UsePreviews does.
func (m *Mailer) SetPreviews(p Previews) { m.previews = p }

// References is the References header m gives an email about the
// notification n.
func (m *Mailer) References(app core.App, n *core.Record) (string, error) {
	return m.references(&Context{App: app}, n)
}
