package auth

import (
	"slices"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

// Helpers for the API endpoints that create workspaces and manage how
// people sign in to them (internal/teams).

// TeamBaseURL is Team.url for a request: the workspace's custom domain,
// else its subdomain when cloud hosted, else the URL setting (the request's
// origin when it is not set).
func TeamBaseURL(e *core.RequestEvent, cfg Config, team *core.Record) string {
	return (&handlers{cfg: cfg}).teamBaseURL(e, team)
}

// EmailSigninEnabled is Team.emailSigninEnabled: the workspace allows email
// sign-in and the deployment can send email.
func EmailSigninEnabled(app core.App, team *core.Record) bool {
	return emailSigninEnabled(app, team)
}

// AllowedDomains returns the names of the workspace's allowed domains, oldest
// first (Team.allowedDomains).
func AllowedDomains(app core.App, teamID string) ([]string, error) {
	names := []string{}
	err := app.DB().Select("name").From("team_domains").
		Where(dbx.HashExp{"teamId": teamID}).OrderBy("createdAt ASC", "id ASC").Column(&names)
	return names, err
}

// PresentTeam is presentTeam for a request. domains are the workspace's
// allowed domains, or nil to leave them out.
func PresentTeam(e *core.RequestEvent, cfg Config, team *core.Record, domains []string) map[string]any {
	return present.Team(team, present.TeamInfo{
		URL:                TeamBaseURL(e, cfg, team),
		EmailSigninEnabled: emailSigninEnabled(e.App, team),
		AllowedDomains:     domains,
	})
}

// PresentTeamRecord is presentTeam outside a request, such as for a live
// update or a webhook: with the workspace's configured URL and its allowed
// domains.
func PresentTeamRecord(app core.App, cfg Config, team *core.Record) (map[string]any, error) {
	domains, err := AllowedDomains(app, team.Id)
	if err != nil {
		return nil, err
	}
	return present.Team(team, present.TeamInfo{
		URL:                TeamURL(cfg, team),
		EmailSigninEnabled: emailSigninEnabled(app, team),
		AllowedDomains:     domains,
	}), nil
}

// NewTransferToken is User.getTransferToken: a one-minute token that GET
// /auth/redirect exchanges for a session of the user, once.
func NewTransferToken(user *core.Record, service string) (string, error) {
	return newTransferToken(user, service)
}

// RecordSignIn is the first half of signIn in server/utils/authentication.ts:
// in tx, it records a workspace user's sign-in and links the user to an
// account when it has none, with its users.signin event when pub is not
// nil. It returns the account to pass to StartSession once tx commits.
func RecordSignIn(tx core.App, e *core.RequestEvent, cfg Config, pub events.Publisher, user, team *core.Record, service string) (*core.Record, error) {
	return signInUser(tx, cfg, pub, user, team, e.RealIP(), service, false)
}

// StartSession is the second half of signIn: it sets the session cookie of
// the account in the workspace and sends the browser to the workspace.
func StartSession(e *core.RequestEvent, cfg Config, account, team *core.Record, service string) error {
	return (&handlers{cfg: cfg}).startSession(e, account, team, service)
}

// AvailableSubdomain is Team.findAvailableSubdomain.
func AvailableSubdomain(app core.App, cfg Config, requested string) (string, error) {
	return availableSubdomain(app, requested, cfg.CloudHosted)
}

// ReservedSubdomain reports whether a subdomain is one of
// RESERVED_SUBDOMAINS, which no workspace may take.
func ReservedSubdomain(subdomain string) bool {
	return slices.Contains(urls.ReservedSubdomains, subdomain)
}

// SignInProvider is a sign-in provider configured for the deployment, as in
// AuthenticationHelper.providers.
type SignInProvider struct {
	// Name is the provider's id, eg "google".
	Name string

	// DisplayName names it, eg "Google".
	DisplayName string
}

// SignInProviders are the OAuth2 providers configured on the accounts
// collection that Outline knows, in the order they are configured. Email
// and passkeys are not among them.
func SignInProviders(app core.App) ([]SignInProvider, error) {
	accounts, err := app.FindCachedCollectionByNameOrId(AccountsCollection)
	if err != nil {
		return nil, err
	}
	var out []SignInProvider
	for _, p := range accounts.OAuth2.Providers {
		if _, ok := providers[p.Name]; !ok {
			continue
		}
		display := p.DisplayName
		if display == "" {
			if provider, err := p.InitProvider(); err == nil {
				display = provider.DisplayName()
			}
		}
		out = append(out, SignInProvider{Name: p.Name, DisplayName: display})
	}
	return out, nil
}
