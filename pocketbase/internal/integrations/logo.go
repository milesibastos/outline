package integrations

import (
	"context"
	"net/http"
	"net/url"
	"strings"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
)

// UploadLogoTask is UploadIntegrationLogoTask, which copies the logo of a
// connected account, such as a Linear workspace's, into file storage.
const UploadLogoTask = "UploadIntegrationLogoTask"

// LogoProps are the props of UploadLogoTask.
type LogoProps struct {
	IntegrationID string `json:"integrationId"`

	// LogoURL is the logo at the service.
	LogoURL string `json:"logoUrl"`

	// SettingsPath is where in the integration's settings the copy's URL
	// goes, such as ["linear", "workspace", "logoUrl"].
	SettingsPath []string `json:"settingsPath"`

	// TokenDomain is the service's domain, such as "linear.app": the
	// integration's token goes with the download only to that domain or its
	// subdomains, so that it never reaches another host the service's answer
	// named. Empty, as for Figma's public avatars, sends no token, except
	// for jobs queued before the field existed (queuedTokenDomains). Node
	// sends the token for every logo.
	TokenDomain string `json:"tokenDomain,omitempty"`
}

// RegisterLogoTask registers UploadLogoTask. It downloads the logo, with
// the integration's token when it is on the service's domain, as an avatar
// attachment of the user who connected it, and saves the attachment's URL in
// the integration's settings.
func RegisterLogoTask(q *jobs.Queue, creator *files.Creator, secretKey string) {
	jobs.Define(q, UploadLogoTask, jobs.TaskOptions{MaxAttempts: 3, Priority: jobs.PriorityNormal}, func(ctx context.Context, app core.App, props LogoProps) error {
		return uploadLogo(ctx, app, creator, secretKey, props)
	})
}

func uploadLogo(ctx context.Context, app core.App, creator *files.Creator, secretKey string, props LogoProps) error {
	if len(props.SettingsPath) == 0 {
		return nil
	}
	integration, err := auth.LiveRecord(app, Collection, props.IntegrationID)
	if err != nil || integration == nil {
		return err
	}
	var header http.Header
	if onDomain(props.LogoURL, tokenDomain(integration, props)) {
		authn, err := IntegrationAuthentication(app, secretKey, integration)
		if err != nil || authn == nil {
			return err
		}
		header = http.Header{"Authorization": {"Bearer " + authn.Token}}
	}
	user, err := auth.LiveRecord(app, "users", integration.GetString("userId"))
	if err != nil || user == nil {
		return err
	}
	attachment, err := creator.CreateFromURL(ctx, &files.Actor{ID: user.Id, TeamID: user.GetString("teamId")}, "logo", props.LogoURL, files.PresetAvatar, header)
	if err != nil || attachment == nil {
		return err
	}

	// The download took a while, so the integration is read again to keep
	// what changed meanwhile.
	kept := false
	err = app.RunInTransaction(func(tx core.App) error {
		fresh, err := auth.LiveRecord(tx, Collection, integration.Id)
		if err != nil || fresh == nil {
			return err
		}
		var settings map[string]any
		_ = fresh.UnmarshalJSONField("settings", &settings)
		fresh.Set("settings", setPath(settings, props.SettingsPath, files.AttachmentURL(attachment)))
		if err := tx.Save(fresh); err != nil {
			return err
		}
		kept = true
		return nil
	})

	// A copy no integration points at, because it is gone or was not
	// saved, is deleted rather than left behind; a retry makes another.
	if err != nil || !kept {
		if delErr := app.Delete(attachment); delErr != nil {
			app.Logger().Warn("Failed to delete an unused integration logo", "attachmentId", attachment.Id, "error", delErr)
		}
	}
	return err
}

// queuedTokenDomains are the domains of the services whose logo jobs sent
// the token before LogoProps.TokenDomain existed, for jobs queued then.
var queuedTokenDomains = map[string]string{"linear": "linear.app"}

// tokenDomain is the domain the integration's token may go to for the logo:
// props.TokenDomain or, for a job queued before it existed, the domain of
// the integration's service.
func tokenDomain(integration *core.Record, props LogoProps) string {
	if props.TokenDomain != "" {
		return props.TokenDomain
	}
	return queuedTokenDomains[integration.GetString("service")]
}

// onDomain reports whether rawURL is on an https host that is domain or one
// of its subdomains.
func onDomain(rawURL, domain string) bool {
	u, err := url.Parse(rawURL)
	if err != nil || domain == "" || u.Scheme != "https" {
		return false
	}
	domain = strings.ToLower(domain)
	host := strings.ToLower(u.Hostname())
	return host == domain || strings.HasSuffix(host, "."+domain)
}

// setPath sets the value at path in m, making the maps on the way, as
// lodash's set does.
func setPath(m map[string]any, path []string, value any) map[string]any {
	if m == nil {
		m = map[string]any{}
	}
	if len(path) == 1 {
		m[path[0]] = value
		return m
	}
	child, _ := m[path[0]].(map[string]any)
	m[path[0]] = setPath(child, path[1:], value)
	return m
}
