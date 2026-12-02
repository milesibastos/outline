package mail

import (
	"cmp"
	"net/url"

	"github.com/milesibastos/outline/pocketbase/internal/policy"
)

// Emails about signing in and the recipient's own account, ports of
// server/emails/templates and plugins/passkeys/server/email/templates.

func init() {
	register(
		&SigninEmail{}, &ConfirmUpdateEmail{}, &EmailUpdatedEmail{}, &ConfirmUserDeleteEmail{},
		&ConfirmTeamDeleteEmail{}, &WelcomeEmail{}, &ShareSubscriptionConfirmEmail{}, &PasskeyCreatedEmail{},
	)
}

// SigninEmail is sent when a user asks for a sign-in link, or a code to
// type on the sign-in page.
type SigninEmail struct {
	Recipient
	Token            string `json:"token,omitempty"`
	TeamURL          string `json:"teamUrl"`
	Client           string `json:"client"`
	VerificationCode string `json:"verificationCode,omitempty"`
}

func (*SigninEmail) Category() Category { return CategoryAuthentication }

func (e *SigninEmail) Build(c *Context) (*Content, error) {
	out := &Content{
		Subject: c.T("Sign-in verification code"),
		Preview: c.T("Here’s your link to sign in to {{ appName }}.", "appName", c.Config.AppName),
	}
	expired := func(kind string) string {
		return c.T("If the " + kind + " expired, you can request a new one from your workspace’s sign-in page at")
	}
	if e.Token != "" {
		link := e.TeamURL + "/auth/email.callback?token=" + url.QueryEscape(e.Token) + "&client=" + url.QueryEscape(e.Client)
		out.Subject = c.T("Magic Sign-in Link")
		out.GoTo = &Action{URL: link, Name: c.T("Sign In")}
		out.Text = "\n" + c.T("Use the link below to sign in") + ":\n\n" + link + "\n\n" + expired("link") + ": " + e.TeamURL + "\n"
		out.Body = Join(
			Heading(Text(c.T("Magic Sign-in Link"))),
			P(Text(c.T("Click the button below to sign in to {{ appName }}.", "appName", c.Config.AppName))),
			EmptySpace(10),
			P(Button(link, Text(c.T("Sign In")))),
			EmptySpace(20),
			P(Text(expired("link")), ": ", A(e.TeamURL, Text(e.TeamURL))),
		)
		return out, nil
	}
	out.Text = "\n" + c.T("Enter this verification code") + ": " + e.VerificationCode + "\n\n" + expired("code") + ": " + e.TeamURL + "\n"
	out.Body = Join(
		Heading(Text(c.T("Sign-in Code"))),
		P(Text(c.T("Enter this code on your workspace’s sign-in page to continue."))),
		EmptySpace(10),
		element("p", []string{"style", "font-size:24px;letter-spacing:0.25em;font-weight:bold;background-color:#F9FAFB;padding:12px;border-radius:4px"}, Text(e.VerificationCode)),
		EmptySpace(20),
		P(Text(expired("code")), ": ", A(e.TeamURL, Text(e.TeamURL))),
	)
	return out, nil
}

// ConfirmUpdateEmail is sent to the new address when a user asks to change
// their email.
type ConfirmUpdateEmail struct {
	Recipient
	Code     string `json:"code"`
	Previous string `json:"previous"`
	TeamURL  string `json:"teamUrl"`
}

func (*ConfirmUpdateEmail) Category() Category { return CategoryAuthentication }

func (e *ConfirmUpdateEmail) Build(c *Context) (*Content, error) {
	link := e.TeamURL + "/api/users.updateEmail?code=" + e.Code
	app := c.Config.AppName
	var text, html string
	if e.Previous != "" {
		text = c.T("You requested to update your {{ appName }} account email. Please follow the link below to confirm the change from {{ previous }} to {{ to }}.", "appName", app, "previous", e.Previous, "to", e.To)
		html = c.T("You requested to update your {{ appName }} account email. Please click below to confirm the change from {{ previous }} to", "appName", app, "previous", e.Previous)
	} else {
		text = c.T("You requested to update your {{ appName }} account email. Please follow the link below to confirm the change to {{ to }}.", "appName", app, "to", e.To)
		html = c.T("You requested to update your {{ appName }} account email. Please click below to confirm the change to", "appName", app)
	}
	return &Content{
		Subject: c.T("Your email update request"),
		Preview: c.T("Here’s your email change confirmation."),
		Text:    "\n" + text + "\n\n  " + link + "\n  ",
		Body: Join(
			Heading(Text(c.T("Your email update request"))),
			P(Text(html), " ", Strong(Text(e.To)), "."),
			EmptySpace(5),
			P(Button(link, Text(c.T("Confirm Change")))),
		),
	}, nil
}

// EmailUpdatedEmail warns the previous address of a user that their email
// changed.
type EmailUpdatedEmail struct {
	Recipient
	Email    string `json:"email"`
	TeamName string `json:"teamName"`
	TeamURL  string `json:"teamUrl"`
}

func (*EmailUpdatedEmail) Category() Category { return CategoryAuthentication }

func (e *EmailUpdatedEmail) Build(c *Context) (*Content, error) {
	app := c.Config.AppName
	advice := c.T("If you did not expect this change, contact your workspace admin immediately to secure your account. Otherwise, no action is required.")
	return &Content{
		Subject: c.T("Your account email was changed"),
		Preview: c.T("The email address on your {{ appName }} account changed.", "appName", app),
		Text: "\n" + c.T("The email address for your {{ appName }} account in the {{ teamName }} workspace was changed to {{ email }}. This address will no longer receive emails for the account.", "appName", app, "teamName", e.TeamName, "email", e.Email) +
			"\n\n" + advice + "\n\n" + e.TeamURL + "\n",
		Body: Join(
			Heading(Text(c.T("Your account email was changed"))),
			P(
				Text(c.T("The email address for your {{ appName }} account in the", "appName", app)), " ",
				A(e.TeamURL, Text(e.TeamName)), " ",
				Text(c.T("workspace was changed to")), " ", Strong(Text(e.Email)), ". ",
				Text(c.T("This address will no longer receive emails for the account.")),
			),
			EmptySpace(5),
			P(Strong(Text(advice))),
		),
	}, nil
}

// ConfirmUserDeleteEmail carries the code a user types to delete their
// account.
type ConfirmUserDeleteEmail struct {
	Recipient
	DeleteConfirmationCode string `json:"deleteConfirmationCode"`
	TeamName               string `json:"teamName"`
	TeamURL                string `json:"teamUrl"`
}

func (*ConfirmUserDeleteEmail) Category() Category { return CategoryNotification }

func (e *ConfirmUserDeleteEmail) Build(c *Context) (*Content, error) {
	app := c.Config.AppName
	return &Content{
		Subject: c.T("Your account deletion request"),
		Preview: c.T("Your requested account deletion code"),
		Text: "\n" + c.T("You requested to permanently delete your {{ appName }} user account in the {{ teamName }} workspace. Please enter the code below to confirm your account deletion.", "appName", app, "teamName", e.TeamName) +
			"\n\n" + c.T("Code") + ": " + e.DeleteConfirmationCode + "\n",
		Body: Join(
			Heading(Text(c.T("Your account deletion request"))),
			P(
				Text(c.T("You requested to permanently delete your {{ appName }} user account in the", "appName", app)), " ",
				A(e.TeamURL, Text(e.TeamName)), " ",
				Text(c.T("workspace. Please enter the code below to confirm your account deletion.")),
			),
			EmptySpace(5),
			P(CopyableCode(e.DeleteConfirmationCode)),
		),
	}, nil
}

// ConfirmTeamDeleteEmail carries the code an admin types to delete their
// workspace.
type ConfirmTeamDeleteEmail struct {
	Recipient
	DeleteConfirmationCode string `json:"deleteConfirmationCode"`
}

func (*ConfirmTeamDeleteEmail) Category() Category { return CategoryNotification }

func (e *ConfirmTeamDeleteEmail) Build(c *Context) (*Content, error) {
	request := c.T("You requested to permanently delete your {{ appName }} workspace. Please enter the code below to confirm your workspace deletion.", "appName", c.Config.AppName)
	return &Content{
		Subject: c.T("Your workspace deletion request"),
		Preview: c.T("Your requested workspace deletion code"),
		Text:    "\n" + request + "\n\n" + c.T("Code") + ": " + e.DeleteConfirmationCode + "\n",
		Body: Join(
			Heading(Text(c.T("Your workspace deletion request"))),
			P(Text(request)),
			EmptySpace(5),
			P(CopyableCode(e.DeleteConfirmationCode)),
		),
	}, nil
}

// WelcomeEmail is sent when an account is created, or an invited user
// first signs in. Guests do not get it.
type WelcomeEmail struct {
	Recipient
	Role    string `json:"role"`
	TeamURL string `json:"teamUrl"`
}

func (*WelcomeEmail) Category() Category { return CategoryNotification }

const guideURL = "https://docs.getoutline.com/s/guide"

func (e *WelcomeEmail) Build(c *Context) (*Content, error) {
	if e.Role == policy.RoleGuest {
		return nil, nil
	}
	app := c.Config.AppName
	welcome := c.T("Welcome to {{ appName }}!", "appName", app)
	about := c.T("{{ appName }} is a place for your team to build and share knowledge.", "appName", app)
	start := c.T("To get started, head to the home screen and try creating a collection to help document your processes, create playbooks, or plan your team’s work.")
	return &Content{
		Subject: welcome,
		Preview: about,
		Text: "\n" + welcome + "\n\n" + about + "\n\n" + start + "\n\n" +
			c.T("Or, learn more about everything {{ appName }} can do in the guide", "appName", app) + ":\n" + guideURL + "\n\n" + e.TeamURL + "/home\n",
		Body: Join(
			Heading(Text(welcome)),
			P(Text(about)),
			P(Text(start)),
			P(Text(c.T("Or, learn more about everything {{ appName }} can do in", "appName", app)), " ", A(guideURL, Text(c.T("the guide"))), "."),
			EmptySpace(10),
			P(Button(e.TeamURL+"/home?ref=welcome-email", Text(c.T("Open {{ appName }}", "appName", app)))),
		),
	}, nil
}

// ShareSubscriptionConfirmEmail asks someone reading a public share to
// confirm they want emails when the document changes.
type ShareSubscriptionConfirmEmail struct {
	Recipient
	DocumentTitle string `json:"documentTitle"`
	ConfirmURL    string `json:"confirmUrl"`
	TeamName      string `json:"teamName,omitempty"`
}

func (*ShareSubscriptionConfirmEmail) Category() Category { return CategoryAuthentication }

func (e *ShareSubscriptionConfirmEmail) Build(c *Context) (*Content, error) {
	app := cmp.Or(e.TeamName, c.Config.AppName)
	title := c.T("Confirm your subscription")
	button := c.T("Confirm Subscription")
	expires := c.T("This link will expire in 24 hours.")
	return &Content{
		Subject: title,
		Preview: c.T("Confirm your subscription to receive updates when “{{ documentTitle }}” changes.", "documentTitle", e.DocumentTitle),
		Text: "\n" + title + "\n\n" +
			c.T("You requested to receive email notifications when “{{ documentTitle }}” is updated on {{ appName }}. Please confirm your subscription by following the link below.", "documentTitle", e.DocumentTitle, "appName", app) +
			"\n\n" + button + ": " + e.ConfirmURL + "\n\n" + expires + "\n",
		Body: Join(
			Heading(Text(title)),
			P(Text(c.T("You requested to receive email notifications when “{{ documentTitle }}” is updated on {{ appName }}.", "documentTitle", e.DocumentTitle, "appName", app))),
			P(Text(c.T("Please confirm your subscription by clicking the button below."))),
			EmptySpace(5),
			P(Button(e.ConfirmURL, Text(button))),
			EmptySpace(5),
			P(Em(Text(expires))),
		),
	}, nil
}

// PasskeyCreatedEmail tells a user a passkey was added to their account.
type PasskeyCreatedEmail struct {
	Recipient
	UserID      string `json:"userId"`
	PasskeyID   string `json:"passkeyId"`
	PasskeyName string `json:"passkeyName"`
	TeamURL     string `json:"teamUrl"`
}

func (*PasskeyCreatedEmail) Category() Category { return CategoryNotification }

func (e *PasskeyCreatedEmail) Build(c *Context) (*Content, error) {
	app := c.Config.AppName
	link := e.TeamURL + "/settings/passkeys"
	title := c.T("New Passkey Created")
	added := c.T("A new passkey has been added to your {{ appName }} account", "appName", app) + ":"
	about := c.T("Passkeys provide a secure, passwordless way to sign in to your account. If you did not create this passkey, please review your account security settings immediately.")
	concerns := c.T("If you have any concerns about your account security, please contact a workspace admin.")
	return &Content{
		Subject: c.T("New passkey added to your {{ appName }} account", "appName", app),
		Preview: c.T("A new passkey was created for your account."),
		Text: "\n" + title + "\n\n" + added + "\n\n" + e.PasskeyName + "\n\n" + about + "\n\n" +
			c.T("You can manage your passkeys at any time") + ":\n" + link + "\n\n---\n\n" + concerns + "\n",
		Body: Join(
			Heading(Text(title)),
			P(Text(added)),
			P(Strong(Text(e.PasskeyName))),
			P(Text(about)),
			EmptySpace(10),
			P(Button(link, Text(c.T("Manage Passkeys")))),
			EmptySpace(10),
			element("p", []string{"style", "font-size:14px;color:#666"}, Text(concerns)),
		),
	}, nil
}
