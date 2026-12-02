package mail

// Emails about the workspace: invitations, exports and webhooks, ports of
// server/emails/templates.

func init() {
	register(
		&InviteEmail{}, &InviteReminderEmail{}, &InviteAcceptedEmail{},
		&ExportSuccessEmail{}, &ExportFailureEmail{}, &WebhookDisabledEmail{},
	)
}

// invite is the props of the invitation emails.
type invite struct {
	Recipient
	Name       string `json:"name"`
	ActorName  string `json:"actorName"`
	ActorEmail string `json:"actorEmail"`
	TeamName   string `json:"teamName"`
	TeamURL    string `json:"teamUrl"`
}

// InviteEmail is sent to someone an admin invites to the workspace.
type InviteEmail struct{ invite }

func (*InviteEmail) Category() Category { return CategoryInvitation }

func (e *InviteEmail) Build(c *Context) (*Content, error) {
	replyTo, err := c.ActorReplyTo()
	if err != nil {
		return nil, err
	}
	app := c.Config.AppName
	join := c.T("Join {{ teamName }} on {{ appName }}", "teamName", e.TeamName, "appName", app)
	inviter := e.ActorName
	if e.ActorEmail != "" {
		inviter += " (" + e.ActorEmail + ")"
	}
	invited := c.T("has invited you to join {{ appName }}, a place for your team to build and share knowledge.", "appName", app)
	return &Content{
		Subject: c.T("{{ actorName }} invited you to join {{ teamName }}’s workspace", "actorName", e.ActorName, "teamName", e.TeamName),
		Preview: c.T("{{ appName }} is a place for your team to build and share knowledge.", "appName", app),
		ReplyTo: replyTo,
		Text:    "\n" + join + "\n\n" + inviter + " " + invited + "\n\n" + c.T("Join now") + ": " + e.TeamURL + "\n",
		Body: Join(
			Heading(Text(join)),
			P(Text(inviter), " ", Text(invited)),
			EmptySpace(10),
			P(Button(e.TeamURL+"?ref=invite-email", Text(c.T("Join now")))),
		),
	}, nil
}

// InviteReminderEmail is sent once to an invited user who has not signed in
// a few days later.
type InviteReminderEmail struct{ invite }

func (*InviteReminderEmail) Category() Category { return CategoryInvitation }

func (e *InviteReminderEmail) Build(c *Context) (*Content, error) {
	app := c.Config.AppName
	actorEmail := ""
	if e.ActorEmail != "" {
		actorEmail = "(" + e.ActorEmail + ")"
	}
	reminder := c.T("This is just a quick reminder that {{ actorName }} {{ actorEmail }} invited you to join them in the {{ teamName }} workspace on {{ appName }}, a place for your team to build and share knowledge.",
		"actorName", e.ActorName, "actorEmail", actorEmail, "teamName", e.TeamName, "appName", app)
	signUp := c.T("If you haven’t signed up yet, you can do so here")
	return &Content{
		Subject: c.T("Reminder") + ": " + c.T("{{ actorName }} invited you to join {{ teamName }}’s workspace", "actorName", e.ActorName, "teamName", e.TeamName),
		Preview: c.T("{{ appName }} is a place for your team to build and share knowledge.", "appName", app),
		Text:    "\n" + reminder + "\n" + c.T("We only send a reminder once.") + "\n\n" + signUp + ": " + e.TeamURL + "\n",
		Body: Join(
			Heading(Text(c.T("Join {{ teamName }} on {{ appName }}", "teamName", e.TeamName, "appName", app))),
			P(Text(reminder)),
			P(Text(signUp), ":"),
			EmptySpace(10),
			P(Button(e.TeamURL+"?ref=invite-reminder-email", Text(c.T("Join now")))),
		),
	}, nil
}

// InviteAcceptedEmail tells a user that someone they invited signed up,
// unless they unsubscribed.
type InviteAcceptedEmail struct {
	Recipient
	InviterID   string `json:"inviterId"`
	InvitedName string `json:"invitedName"`
	TeamURL     string `json:"teamUrl"`
}

func (*InviteAcceptedEmail) Category() Category { return CategoryNotification }

func (e *InviteAcceptedEmail) Build(c *Context) (*Content, error) {
	inviter, err := c.find("users", e.InviterID, false)
	if err != nil || inviter == nil || !SubscribedTo(inviter, EventInviteAccepted) {
		return nil, err
	}
	app := c.Config.AppName
	news := c.T("Great news, {{ invitedName }} just accepted your invitation and has created an account. You can now start collaborating on documents.", "invitedName", e.InvitedName)
	open := c.T("Open {{ appName }}", "appName", app)
	return &Content{
		Subject:        c.T("{{ invitedName }} has joined your {{ appName }} workspace", "invitedName", e.InvitedName, "appName", app),
		Preview:        c.T("Great news, {{ invitedName }} accepted your invitation", "invitedName", e.InvitedName),
		UnsubscribeURL: c.UnsubscribeURL(e.InviterID, EventInviteAccepted),
		Text:           "\n" + news + "\n\n" + open + ": " + e.TeamURL + "\n",
		Body: Join(
			Heading(Text(c.T("{{ invitedName }} has joined your workspace", "invitedName", e.InvitedName))),
			P(Text(news)),
			EmptySpace(10),
			P(Button(e.TeamURL, Text(open))),
		),
	}, nil
}

// export is the props of the export emails.
type export struct {
	Recipient
	UserID  string `json:"userId"`
	TeamURL string `json:"teamUrl"`
	TeamID  string `json:"teamId"`
}

// exportExpiryDays is FileOperation.expiryDays.
const exportExpiryDays = 15

// ExportSuccessEmail links to a finished data export.
type ExportSuccessEmail struct {
	export
	ID string `json:"id"`
}

func (*ExportSuccessEmail) Category() Category { return CategoryNotification }

func (e *ExportSuccessEmail) Build(c *Context) (*Content, error) {
	link := e.TeamURL + "/api/fileOperations.redirect?id=" + e.ID
	title := c.T("Your Data Export")
	complete := c.T("Your requested data export is complete. You can download it from the link below in a browser that is logged in to your account.")
	expiry := c.T("This export will be available to download for {{ days }} days.", "days", exportExpiryDays)
	return &Content{
		Subject:        c.T("Your requested export"),
		Preview:        c.T("Here’s your requested data export from {{ appName }}", "appName", c.Config.AppName),
		GoTo:           &Action{URL: link, Name: c.T("Download export")},
		UnsubscribeURL: c.UnsubscribeURL(e.UserID, EventExportCompleted),
		Text:           "\n" + title + "\n\n" + complete + "\n\n" + expiry + "\n\n" + link + "\n",
		Body: Join(
			Heading(Text(title)),
			P(Text(complete)),
			P(Text(expiry)),
			EmptySpace(10),
			P(Button(link, Text(c.T("Download")))),
		),
	}, nil
}

// ExportFailureEmail tells a user their data export failed.
type ExportFailureEmail struct{ export }

func (*ExportFailureEmail) Category() Category { return CategoryNotification }

func (e *ExportFailureEmail) Build(c *Context) (*Content, error) {
	link := e.TeamURL + "/settings/export"
	title := c.T("Your Data Export")
	return &Content{
		Subject:        c.T("Your requested export"),
		Preview:        c.T("Sorry, your requested data export has failed"),
		UnsubscribeURL: c.UnsubscribeURL(e.UserID, EventExportCompleted),
		Text: "\n" + title + "\n\n" +
			c.T("Sorry, your requested data export has failed. Please visit the admin section to try again – if the problem persists, please contact support.") + "\n",
		Body: Join(
			Heading(Text(title)),
			P(
				Text(c.T("Sorry, your requested data export has failed. Please visit the")), " ",
				element("a", []string{"href", link, "rel", "noreferrer", "target", "_blank"}, Text(c.T("admin section"))), ". ",
				Text(c.T("to try again – if the problem persists, please contact support.")),
			),
			EmptySpace(10),
			P(Button(link, Text(c.T("Go to export")))),
		),
	}, nil
}

// WebhookDisabledEmail tells a webhook's creator it was disabled after
// failing too often.
type WebhookDisabledEmail struct {
	Recipient
	TeamURL     string `json:"teamUrl"`
	WebhookName string `json:"webhookName"`
}

func (*WebhookDisabledEmail) Category() Category { return CategoryNotification }

func (e *WebhookDisabledEmail) Build(c *Context) (*Content, error) {
	link := e.TeamURL + "/settings/webhooks"
	disabled := c.T("Your webhook ({{ webhookName }}) has been automatically disabled due to a high failure rate in recent delivery attempts. You can re-enable it by editing the webhook.", "webhookName", e.WebhookName)
	settings := c.T("Webhook settings")
	return &Content{
		Subject: c.T("Warning") + ": " + c.T("Webhook disabled"),
		Preview: c.T("Your webhook ({{ webhookName }}) has been disabled", "webhookName", e.WebhookName),
		Text:    "\n" + disabled + "\n\n" + settings + ": " + link + "\n",
		Body: Join(
			Heading(Text(c.T("Webhook disabled"))),
			P(Text(disabled)),
			EmptySpace(10),
			P(Button(link, Text(settings))),
		),
	}, nil
}
