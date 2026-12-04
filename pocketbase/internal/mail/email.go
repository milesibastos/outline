package mail

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"maps"
	netmail "net/mail"
	"reflect"
	"regexp"
	"runtime/debug"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/mailer"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/security"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/env"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

// Config is what the email templates need from the Node server's
// environment.
type Config struct {
	// URL is Outline's public URL (URL).
	URL string
	// CDNURL serves the email logo when cloud hosted (CDN_URL).
	CDNURL string
	// AppName names the app in emails (APP_NAME), "Outline" by default.
	AppName string
	// CloudHosted is DEPLOYMENT=hosted.
	CloudHosted bool
	// DefaultLanguage is the language of a recipient with none, in CLDR
	// format (DEFAULT_LANGUAGE), "en_US" by default.
	DefaultLanguage string
	// SecretKey signs unsubscribe and tracking links (SECRET_KEY).
	SecretKey string
	// ReplyTo is the default Reply-To address (SMTP_REPLY_EMAIL).
	ReplyTo string
	// LocalesDir holds the translations, shared/i18n/locales. Without it
	// emails are in English.
	LocalesDir string
}

// ConfigFromEnv reads Config from the environment. The translations are
// looked up under WEB_ROOT, or else from the working directory and its parent.
func ConfigFromEnv() Config {
	return Config{
		URL:             strings.TrimRight(env.Get("URL"), "/"),
		CDNURL:          strings.TrimRight(env.Get("CDN_URL"), "/"),
		AppName:         env.Get("APP_NAME"),
		CloudHosted:     env.Get("DEPLOYMENT") == "hosted",
		DefaultLanguage: env.Get("DEFAULT_LANGUAGE"),
		SecretKey:       env.Get("SECRET_KEY"),
		ReplyTo:         replyToHeader(env.Get("SMTP_REPLY_EMAIL")),
		LocalesDir:      findLocalesDir(),
	}
}

// replyToHeader is SMTP_REPLY_EMAIL as a Reply-To header. A display name is
// quoted or encoded as nodemailer writes it, so that "Company, Inc.
// <reply@example.com>" is one address and a non-ASCII name leaves the
// address readable. A value without a name, or one ParseMailbox refuses,
// which ConfigureFromEnv reports, is kept as it is.
func replyToHeader(value string) string {
	addr, err := ParseMailbox(value)
	if err != nil || addr.Name == "" {
		return value
	}
	return addr.String()
}

func (c Config) withDefaults() Config {
	c.AppName = cmp.Or(c.AppName, "Outline")
	c.DefaultLanguage = cmp.Or(c.DefaultLanguage, "en_US")
	return c
}

func (c Config) cdnURL() string { return cmp.Or(c.CDNURL, c.URL) }

// Category is EmailMessageCategory, the broad kind of an email.
type Category string

const (
	CategoryAuthentication Category = "authentication"
	CategoryInvitation     Category = "invitation"
	CategoryNotification   Category = "notification"
)

// Recipient is EmailProps, the props every template has. Templates embed
// it.
type Recipient struct {
	// To is the address the email is sent to. Without one it is not sent.
	To string `json:"to"`
	// Language is the recipient's language in CLDR format, eg "en_US".
	Language string `json:"language,omitempty"`
}

func (r *Recipient) recipient() *Recipient { return r }

// Template is an email template, a port of a BaseEmail subclass named like
// the Go type. Its fields are the class's props with the same JSON names,
// so it is queued as the Node server queues it.
type Template interface {
	recipient() *Recipient
	// Category is the kind of email, used to tag it.
	Category() Category
	// Build loads what the email needs, like beforeSend, and renders it.
	// It returns nil when the email should not be sent.
	Build(c *Context) (*Content, error)
}

// Content is a rendered email.
type Content struct {
	Subject string
	// Preview is the text mail clients show in the list of messages.
	Preview string
	// Text is the plain-text version.
	Text string
	// Body is the content of components/Body; the layout, header and
	// footer are added around it.
	Body HTML
	// GoTo is the layout's goToAction.
	GoTo *Action
	// FromName replaces the sender's name with "<FromName> via <app>".
	FromName string
	// ReplyTo replaces the default Reply-To address.
	ReplyTo string
	// UnsubscribeURL is linked in the footer and sent as a one-click
	// List-Unsubscribe header.
	UnsubscribeURL string
	// FooterLinks are the Footer's children, linked above the unsubscribe
	// link.
	FooterLinks []Action
}

// Context is what a template builds an email with.
type Context struct {
	App    core.App
	Config Config
	// Notification is the notification the email is about, if any.
	Notification *core.Record

	ctx      context.Context
	previews Previews
	locale   string // CLDR
	tr       *translations
}

// T translates key into the recipient's language. vars are name, value
// pairs for the key's {{ name }} placeholders.
func (c *Context) T(key string, vars ...any) string {
	return c.tr.T(c.locale, c.Config.DefaultLanguage, key, vars...)
}

// find returns the record of collection with id, or nil when there is
// none. Unless includeDeleted, a deleted record counts as none, as
// Sequelize's paranoid findByPk.
func (c *Context) find(collection, id string, includeDeleted bool) (*core.Record, error) {
	if id == "" {
		return nil, nil
	}
	r, err := c.App.FindRecordById(collection, id)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !includeDeleted && !r.GetDateTime("deletedAt").IsZero() {
		return nil, nil
	}
	return r, err
}

// UnsubscribeURL is NotificationSettingsHelper.unsubscribeUrl: a link that
// unsubscribes the user from an event's emails without signing in.
func (c *Context) UnsubscribeURL(userID, eventType string) string {
	token := sha256Hex(userID + "-" + c.Config.SecretKey + "-" + eventType)
	return c.Config.URL + "/api/notifications.unsubscribe?token=" + token + "&userId=" + userID + "&eventType=" + eventType
}

// sha256Hex is the hex SHA-256 of s, as the Node server signs its
// unsubscribe and tracking links.
func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// ActorReplyTo is the replyTo of the templates that answer the person who
// caused a notification: the actor's address, when the recipient may see
// it.
func (c *Context) ActorReplyTo() (string, error) {
	n := c.Notification
	if n == nil {
		return "", nil
	}
	user, err := c.find("users", n.GetString("userId"), false)
	if err != nil || user == nil {
		return "", err
	}
	actor, err := c.find("users", n.GetString("actorId"), false)
	if err != nil || actor == nil || actor.GetString("email") == "" {
		return "", err
	}
	viewer, err := policy.ActorFor(c.App, user)
	if err != nil {
		return "", err
	}
	if !policy.CanReadEmail(viewer, actor) {
		return "", nil
	}
	return actor.GetString("email"), nil
}

// Mailer renders templates and sends them through the job queue.
type Mailer struct {
	cfg      Config
	tr       *translations
	task     *jobs.Task[taskProps]
	previews Previews
}

// New returns a Mailer that queues emails on q. Without a queue it only
// sends them right away (SendNow, in tests).
func New(cfg Config, q *jobs.Queue) *Mailer {
	m := &Mailer{cfg: cfg.withDefaults()}
	m.tr = newTranslations(m.cfg.LocalesDir)
	if q != nil {
		// EmailTask, with BaseEmail.schedule's options: 5 attempts from a
		// minute apart.
		task := jobs.Define(q, "EmailTask", jobs.TaskOptions{MaxAttempts: 5, Backoff: time.Minute, Timeout: emailTimeout},
			m.performWithin)
		m.task = &task
	}
	return m
}

// emailTimeout bounds an attempt, as nodemailer's socket timeouts do.
// PocketBase's SMTP client sets no deadlines, so a server that stops
// answering would otherwise hold a task worker, and the queue's Stop, for
// good.
const emailTimeout = 5 * time.Minute

// performWithin runs perform until ctx is done. The SMTP client cannot be
// cancelled, so an abandoned attempt ends in the background; a panic in it
// becomes the attempt's error, as the queue does for its handlers.
func (m *Mailer) performWithin(ctx context.Context, app core.App, p taskProps) error {
	done := make(chan error, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				done <- fmt.Errorf("panic: %v\n%s", r, debug.Stack())
			}
		}()
		done <- m.perform(ctx, app, p)
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return fmt.Errorf("send %s: %w", p.TemplateName, ctx.Err())
	}
}

const storeKey = "outline.mailer"

// mailerOf is the app's Mailer, set by Register.
func mailerOf(app core.App) (*Mailer, error) {
	m, _ := app.Store().Get(storeKey).(*Mailer)
	if m == nil || m.task == nil {
		return nil, errors.New("mail: Register the mailer with a job queue before scheduling emails")
	}
	return m, nil
}

// taskProps is EmailTask's payload: the template's name and props, and the
// notification it is about.
type taskProps struct {
	TemplateName   string          `json:"templateName"`
	Props          json.RawMessage `json:"props"`
	NotificationID string          `json:"notificationId,omitempty"`
}

// templates are the templates by name, the EmailTask registry.
var templates = map[string]reflect.Type{}

func register(ts ...Template) {
	for _, t := range ts {
		typ := reflect.TypeOf(t).Elem()
		templates[typ.Name()] = typ
	}
}

func templateName(t Template) string { return reflect.TypeOf(t).Elem().Name() }

// Schedule queues an email, as BaseEmail.schedule does. It does nothing
// when email is not configured. Pass the transaction's app so the email
// is only sent if it commits.
func Schedule(app core.App, t Template) error {
	return schedule(app, t, "", 0)
}

// ScheduleNotification queues an email about a notification to be sent
// after delay: it is not sent once the notification was seen, threads with
// the emails about the same document, and marks the notification emailed.
func ScheduleNotification(app core.App, t Template, notificationID string, delay time.Duration) error {
	return schedule(app, t, notificationID, delay)
}

func schedule(app core.App, t Template, notificationID string, delay time.Duration) error {
	name := templateName(t)
	if !Enabled(app) {
		app.Logger().Info("Email not sent: SMTP is not configured", "template", name)
		return nil
	}
	m, err := mailerOf(app)
	if err != nil {
		return err
	}

	// EmailTask finds the template by name, so an unregistered one would
	// only fail there, on every attempt.
	if _, ok := templates[name]; !ok {
		return fmt.Errorf("mail: %s is not a registered email template", name)
	}
	props, err := json.Marshal(t)
	if err != nil {
		return err
	}
	return m.task.ScheduleWith(app, taskProps{TemplateName: name, Props: props, NotificationID: notificationID}, jobs.Options{Delay: delay})
}

// perform is EmailTask.perform.
func (m *Mailer) perform(ctx context.Context, app core.App, p taskProps) error {
	typ, ok := templates[p.TemplateName]
	if !ok {
		return fmt.Errorf("email template %q does not exist", p.TemplateName)
	}
	t := reflect.New(typ).Interface().(Template)
	if err := json.Unmarshal(p.Props, t); err != nil {
		return fmt.Errorf("decode %s props: %w", p.TemplateName, err)
	}
	return m.send(ctx, app, t, p.NotificationID)
}

// delayedAfter is how old a notification is when its email says it may be
// out of date.
const delayedAfter = 30 * time.Minute

// send is BaseEmail.send.
func (m *Mailer) send(ctx context.Context, app core.App, t Template, notificationID string) error {
	name := templateName(t)
	log := app.Logger().With("template", name)
	r := t.recipient()
	c := &Context{App: app, Config: m.cfg, ctx: ctx, previews: m.previews, locale: cmp.Or(r.Language, m.cfg.DefaultLanguage), tr: m.tr}

	if notificationID != "" {
		n, err := c.find("notifications", notificationID, true)
		if err != nil {
			return err
		}
		if n != nil && !n.GetDateTime("viewedAt").IsZero() {
			log.Info("Email not sent: the notification was already viewed")
			return nil
		}
		c.Notification = n
	}

	content, err := t.Build(c)
	if err != nil {
		return err
	}
	if content == nil {
		log.Info("Email not sent: the template skipped it")
		return nil
	}
	if r.To == "" {
		log.Info("Email not sent: no address")
		return nil
	}
	if !Enabled(app) {
		log.Warn("No mail transport available")
		return nil
	}

	msg, err := m.message(c, name, t.Category(), r.To, content)
	if err != nil {
		return err
	}
	log.Info("Sending email", "subject", msg.Subject, "to", r.To)
	if err := app.NewMailClient().Send(msg); err != nil {
		return fmt.Errorf("send %s to %s: %w", name, r.To, err) // the queue retries
	}

	// Only emailedAt is written, as Sequelize saves only changed fields:
	// saving the record loaded before the send would undo a viewedAt or
	// archivedAt set meanwhile.
	if n := c.Notification; n != nil {
		_, err := app.NonconcurrentDB().Update("notifications",
			dbx.Params{"emailedAt": types.NowDateTime().String()}, dbx.HashExp{"id": n.Id}).Execute()
		if err != nil {
			log.Error("Failed to update notification", "notificationId", n.Id, "error", err)
		}
	}
	return nil
}

//go:embed assets/header-logo.png
var logo []byte

// logoContentID is the Content-ID of the attached logo.
const logoContentID = "header-image"

// message renders content into the message mailer.sendMail sends.
func (m *Mailer) message(c *Context, name string, category Category, to string, content *Content) (*mailer.Message, error) {
	cfg := m.cfg
	lang := cldrToBCP47(c.locale)
	dir := "ltr"
	if isRTL(lang) {
		dir = "rtl"
	}

	// A considerable delay is noted in the body, as a new subject would
	// break threading.
	var notice string
	if n := c.Notification; n != nil && n.GetDateTime("createdAt").Time().Before(time.Now().Add(-delayedAfter)) {
		notice = c.T("This notification was delayed and may be out of date.")
	}

	markup := layout(dir, content.Preview, content.GoTo,
		header(cfg),
		body(notice, content.Body),
		footer(cfg, dir, content.FooterLinks, content.UnsubscribeURL, c.T("Unsubscribe from these emails")),
	)
	if n := c.Notification; n != nil {
		markup = Join(markup, HTML(`<img src="`+html.EscapeString(m.pixelURL(n.Id))+`" alt="" width="1" height="1"/>`))
	}

	text := content.Text
	if notice != "" {
		text = notice + "\n\n" + text
	}

	sender := senderAddress(c.App)
	from, err := m.from(sender, category, content.FromName)
	if err != nil {
		return nil, err
	}
	msg := &mailer.Message{
		From:    from,
		To:      []netmail.Address{{Address: to}},
		Subject: headerText(content.Subject),
		HTML:    document(content.Subject, lang, dir, markup),
		Text:    text,
		Headers: map[string]string{"Reply-To": cmp.Or(content.ReplyTo, cfg.ReplyTo, sender.String())},
	}
	if !cfg.CloudHosted {
		msg.InlineAttachments = map[string]io.Reader{logoContentID: bytes.NewReader(logo)}
	}
	if n := c.Notification; n != nil {
		msg.Headers["Message-ID"] = m.messageID(n.Id)
		refs, err := m.references(c, n)
		if err != nil {
			return nil, err
		}
		if refs != "" {
			msg.Headers["References"] = refs
			msg.Headers["In-Reply-To"] = refs
		}
	}
	if u := content.UnsubscribeURL; u != "" {
		msg.Headers["List-Unsubscribe"] = "<" + u + ">"
		msg.Headers["List-Unsubscribe-Post"] = "List-Unsubscribe=One-Click"
	}
	maps.Copy(msg.Headers, tagHeaders(c.App.Settings().SMTP.Host, category, name))
	return msg, nil
}

// headerNewlines are the line breaks nodemailer turns into spaces in a
// header. The SMTP client drops them instead, which would join the lines
// of a quoted comment in a subject.
var headerNewlines = strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ")

// headerText is a header value with its line breaks as spaces, as
// nodemailer writes it.
func headerText(s string) string { return headerNewlines.Replace(s) }

// senderAddress is the configured sender, SMTP_FROM_EMAIL.
func senderAddress(app core.App) *netmail.Address {
	meta := app.Settings().Meta
	return &netmail.Address{Name: meta.SenderName, Address: meta.SenderAddress}
}

// from is BaseEmail.from: the configured sender, named after the person
// who caused the email when there is one. Authentication emails come from
// a random noreply address when cloud hosted.
func (m *Mailer) from(sender *netmail.Address, category Category, fromName string) (netmail.Address, error) {
	from := *sender
	_, domain, ok := strings.Cut(from.Address, "@")
	if !ok {
		return from, fmt.Errorf("SMTP_FROM_EMAIL is not a valid email address: %q", from.Address)
	}
	if fromName != "" {
		from.Name = fromName + " via " + m.cfg.AppName
	}
	if m.cfg.CloudHosted && category == CategoryAuthentication {
		from.Address = "noreply-" + security.RandomString(24) + "@" + domain
	}
	from.Name = displayName(from.Name)
	return from, nil
}

// displayName makes name safe to write as the From header's display name.
// PocketBase's mailer writes it as it is, encoding only non-ASCII text, so
// a name with a comma would break the header and one with an address in
// angle brackets would show that address. Such a name is quoted, or
// base64-encoded when it is not ASCII, as nodemailer does.
func displayName(name string) string {
	if !strings.ContainsAny(name, `"(),.:;<>@[\]`) {
		return name
	}
	return strings.TrimSuffix((&netmail.Address{Name: name}).String(), " <@>")
}

// pixelURL is Notification.pixelUrl: an image that marks the notification
// read when the email is opened.
func (m *Mailer) pixelURL(notificationID string) string {
	return m.cfg.URL + "/api/notifications.pixel?token=" + sha256Hex(notificationID+"-"+m.cfg.SecretKey) + "&id=" + notificationID
}

// messageID is Notification.emailMessageId.
func (m *Mailer) messageID(name string) string {
	return "<" + name + "@" + urls.BaseDomain(m.cfg.URL) + ">"
}

// references is Notification.emailReferences: the message the email
// threads under, by the document or comment thread it is about.
func (m *Mailer) references(c *Context, n *core.Record) (string, error) {
	documentID := n.GetString("documentId")
	var name string
	switch n.GetString("event") {
	case EventPublishDocument, EventUpdateDocument:
		name = documentID + "-updates"
	case EventGroupMentionedInComment, EventGroupMentionedInDocument:
		name = documentID + "-group-mentions"
	case EventMentionedInDocument, EventMentionedInComment:
		name = documentID + "-mentions"
	case EventCreateComment:
		comment, err := c.find("comments", n.GetString("commentId"), true)
		if err != nil {
			return "", err
		}
		var parent, id string
		if comment != nil {
			parent, id = comment.GetString("parentCommentId"), comment.Id
		}
		name = cmp.Or(parent, id, "undefined") + "-comments"
	default:
		return "", nil
	}
	return m.messageID(name), nil
}

var (
	mailgun  = regexp.MustCompile(`(?i)mailgun`)
	ses      = regexp.MustCompile(`(?i)amazonaws|(?:^|\s)ses\b`)
	postmark = regexp.MustCompile(`(?i)postmark`)
)

// tagHeaders is Mailer.tagHeaders: the provider's header for tagging a
// message for reporting. Mailgun gets one X-Mailgun-Tag (the template),
// as PocketBase's mailer sets each header once.
func tagHeaders(host string, category Category, template string) map[string]string {
	switch {
	case mailgun.MatchString(host):
		return map[string]string{"X-Mailgun-Tag": template}
	case ses.MatchString(host):
		return map[string]string{"X-SES-MESSAGE-TAGS": "category=" + string(category) + ", template=" + template}
	case postmark.MatchString(host):
		return map[string]string{"X-PM-Tag": template}
	}
	return nil
}
