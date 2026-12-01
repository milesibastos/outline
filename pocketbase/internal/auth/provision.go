package auth

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"
)

// Profile is what a sign-in provider tells us about the person signing in,
// already shaped the way Outline's accountProvisioner expects it.
type Profile struct {
	// Provider is the provider name, eg "google" or "oidc". It is both the
	// PocketBase OAuth2 provider and Outline's authentication_providers.name.
	Provider string
	// Subject is the person's stable id at the provider ("sub").
	Subject string
	// ProviderID identifies the provider instance for a workspace, Outline's
	// authentication_providers.providerId: the Google Workspace domain, or
	// the OIDC host.
	ProviderID string

	Email         string
	EmailVerified bool
	Name          string
	AvatarURL     string
	Language      string

	// Domain is checked against the workspace's allowed domains when an
	// unknown provider is connected to an existing workspace.
	Domain string
	// TeamName and Subdomain are used when the sign-in creates a workspace.
	TeamName  string
	Subdomain string

	AccessToken  string
	RefreshToken string
	Expiry       time.Time
	Scopes       []string
}

// Result is the outcome of a successful sign-in.
type Result struct {
	Account   *core.Record
	User      *core.Record
	Team      *core.Record
	IsNewTeam bool
	IsNewUser bool
}

// Provision applies Outline's workspace rules to a sign-in and returns the
// workspace user plus the PocketBase account the session is issued for. It is
// a port of server/commands/accountProvisioner.ts (teamProvisioner and
// userProvisioner), with one addition: the user is linked to an account.
//
// teamID is the workspace the request came from, if one could be resolved.
func Provision(app core.App, teamID string, p Profile, ip string) (*Result, error) {
	var result *Result
	err := app.RunInTransaction(func(tx core.App) error {
		// A personal Google account has no Workspace domain, and with no
		// workspace from the request it cannot pick or create one, so use
		// the one workspace its email already belongs to.
		if p.Provider == "google" && p.ProviderID == "" && teamID == "" {
			id, err := teamFromExistingUsers(tx, p.Email)
			if err != nil {
				return err
			}
			teamID = id
		}

		if p.Provider == "oidc" && teamID != "" {
			id, err := resolveOIDCProviderID(tx, teamID, p.ProviderID, p.Domain)
			if err != nil {
				return err
			}
			p.ProviderID = id
		}

		team, provider, isNewTeam, err := provisionTeam(tx, teamID, p)
		if err != nil {
			return err
		}
		if !provider.GetBool("enabled") {
			return errProviderDisabled()
		}

		role := ""
		if isNewTeam {
			role = "admin"
		}
		user, isNewUser, err := provisionUser(tx, team, provider, p, role, ip)
		if err != nil {
			return err
		}

		account, err := linkAccount(tx, user, p)
		if err != nil {
			return err
		}

		result = &Result{
			Account:   account,
			User:      user,
			Team:      team,
			IsNewTeam: isNewTeam,
			IsNewUser: isNewUser,
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// provisionTeam is teamProvisioner.ts for a self-hosted deployment.
func provisionTeam(tx core.App, teamID string, p Profile) (team, provider *core.Record, isNew bool, err error) {
	filter := "name = {:name} && providerId = {:providerId}"
	params := dbx.Params{"name": p.Provider, "providerId": p.ProviderID}
	if teamID != "" {
		filter += " && teamId = {:teamId}"
		params["teamId"] = teamID
	}

	// Prefer a provider whose workspace is not deleted.
	found, err := tx.FindRecordsByFilter("authentication_providers",
		filter+" && teamId.deletedAt = ''", "-enabled", 1, 0, params)
	if err != nil {
		return nil, nil, false, err
	}
	if len(found) == 0 {
		deleted, err := tx.FindRecordsByFilter("authentication_providers",
			filter+" && teamId.deletedAt != ''", "", 1, 0, params)
		if err != nil {
			return nil, nil, false, err
		}
		if len(deleted) > 0 {
			return nil, nil, false, errTeamPendingDeletion()
		}
	}

	if len(found) > 0 {
		provider = found[0]
		team, err = tx.FindRecordById("teams", provider.GetString("teamId"))
		if err != nil {
			return nil, nil, false, err
		}
		return team, provider, false, nil
	}

	if teamID != "" {
		// A workspace exists but has not seen this provider before. In a
		// self-hosted deployment the provider is connected to it when the
		// domain is allowed.
		team, err = tx.FindRecordById("teams", teamID)
		if err != nil {
			return nil, nil, false, err
		}
		if p.Domain == "" {
			return nil, nil, false, errInvalidAuthentication("")
		}
		allowed, err := isDomainAllowed(tx, team.Id, p.Domain)
		if err != nil {
			return nil, nil, false, err
		}
		if !allowed {
			return nil, nil, false, errDomainNotAllowed()
		}
		provider, err = createProvider(tx, team.Id, p)
		if err != nil {
			return nil, nil, false, err
		}
		return team, provider, false, nil
	}

	// No workspace yet: create one with this provider.
	if p.Subdomain == "" {
		return nil, nil, false, errInvalidAuthentication("A workspace cannot be created from this account")
	}
	subdomain, err := availableSubdomain(tx, p.Subdomain)
	if err != nil {
		return nil, nil, false, err
	}
	teams, err := tx.FindCollectionByNameOrId("teams")
	if err != nil {
		return nil, nil, false, err
	}
	team = core.NewRecord(teams)
	name := p.TeamName
	if name == "" {
		name = "Wiki"
	}
	team.Set("name", name)
	team.Set("subdomain", subdomain)
	team.Set("defaultUserRole", "member")
	team.Set("sharing", true)
	team.Set("documentEmbeds", true)
	team.Set("guestSignin", true)
	team.Set("memberCollectionCreate", true)
	team.Set("memberTeamCreate", true)
	if err := tx.Save(team); err != nil {
		return nil, nil, false, err
	}
	provider, err = createProvider(tx, team.Id, p)
	if err != nil {
		return nil, nil, false, err
	}
	return team, provider, true, nil
}

func createProvider(tx core.App, teamID string, p Profile) (*core.Record, error) {
	c, err := tx.FindCollectionByNameOrId("authentication_providers")
	if err != nil {
		return nil, err
	}
	r := core.NewRecord(c)
	r.Set("name", p.Provider)
	r.Set("providerId", p.ProviderID)
	r.Set("enabled", true)
	r.Set("teamId", teamID)
	return r, tx.Save(r)
}

// resolveOIDCProviderID is plugins/oidc/server/auth/resolveProviderId.ts:
// a workspace has a single OIDC provider whose id follows the configured host.
func resolveOIDCProviderID(tx core.App, teamID, hostname, domain string) (string, error) {
	var existing *core.Record
	for _, candidate := range []string{hostname, domain, ""} {
		filter := "name = 'oidc' && teamId = {:teamId}"
		if candidate != "" {
			filter += " && providerId = {:providerId}"
		}
		found, err := tx.FindRecordsByFilter("authentication_providers", filter, "", 1, 0,
			dbx.Params{"teamId": teamID, "providerId": candidate})
		if err != nil {
			return "", err
		}
		if len(found) > 0 {
			existing = found[0]
			break
		}
	}
	if existing == nil || existing.GetString("providerId") == hostname {
		return hostname, nil
	}
	previous := existing.GetString("providerId")
	existing.Set("providerId", hostname)
	if err := tx.Save(existing); err != nil {
		tx.Logger().Warn("Could not update OIDC authentication provider identifier",
			"providerId", previous, "hostname", hostname, "error", err)
		return previous, nil
	}
	return hostname, nil
}

// provisionUser is userProvisioner.ts.
func provisionUser(tx core.App, team, provider *core.Record, p Profile, role, ip string) (*core.Record, bool, error) {
	now := types.NowDateTime()

	// Someone has signed in with this identity before. External ids are only
	// unique within one kind of provider, so match on the provider name too.
	auths, err := tx.FindRecordsByFilter("user_authentications",
		"providerId = {:subject} && userId.teamId = {:teamId} && authenticationProviderId.name = {:name}",
		"", 1, 0, dbx.Params{"subject": p.Subject, "teamId": team.Id, "name": p.Provider})
	if err != nil {
		return nil, false, err
	}
	if len(auths) > 0 {
		auth := auths[0]
		user, err := tx.FindRecordById("users", auth.GetString("userId"))
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, false, err
		}
		if user != nil && user.GetDateTime("deletedAt").IsZero() {
			// The provider moved (eg a new Google Workspace domain):
			// migrate the authentication to the provider in use.
			auth.Set("authenticationProviderId", provider.Id)
			setTokens(auth, p)
			if err := tx.Save(auth); err != nil {
				return nil, false, err
			}
			if p.EmailVerified {
				user.Set("email", p.Email)
			}
			user.Set("lastActiveAt", now)
			user.Set("lastActiveIp", ip)
			if err := tx.Save(user); err != nil {
				return nil, false, err
			}
			return user, false, nil
		}
		// The user was deleted: drop the stale authentication and carry on
		// as a new sign-in (outline/outline#2022).
		if err := tx.Delete(auth); err != nil {
			return nil, false, err
		}
	}

	// A user may exist without an authentication: an invite, or a user who
	// signed in with another provider before.
	existing, err := findUserByEmail(tx, team.Id, p.Email)
	if err != nil {
		return nil, false, err
	}
	domains, err := allowedDomains(tx, team.Id)
	if err != nil {
		return nil, false, err
	}

	// Unverified emails cannot match an existing user or pass allowed domains.
	if !p.EmailVerified && (existing != nil || len(domains) > 0) {
		return nil, false, errInvalidAuthentication(fmt.Sprintf(
			"Your email address has not been verified by %s. Please verify your email and try signing in again.",
			providerDisplayName(p.Provider)))
	}

	if existing != nil {
		// An invite is a user that has never been active.
		isInvite := existing.GetDateTime("lastActiveAt").IsZero()
		existing.Set("name", p.Name)
		if p.AvatarURL != "" {
			existing.Set("avatarUrl", p.AvatarURL)
		}
		existing.Set("lastActiveAt", now)
		existing.Set("lastActiveIp", ip)
		if err := tx.Save(existing); err != nil {
			return nil, false, err
		}
		if err := createUserAuthentication(tx, existing.Id, provider.Id, p); err != nil {
			return nil, false, err
		}
		return existing, isInvite, nil
	}

	// An entirely new user.
	if team.GetBool("inviteRequired") {
		tx.Logger().Info("Sign in without invitation", "teamId", team.Id, "email", p.Email)
		return nil, false, errInviteRequired()
	}
	if !domainAllowedIn(domains, p.Email) {
		return nil, false, errDomainNotAllowed()
	}

	if role == "" {
		role = team.GetString("defaultUserRole")
	}
	if role == "" {
		role = "member"
	}
	users, err := tx.FindCollectionByNameOrId("users")
	if err != nil {
		return nil, false, err
	}
	user := core.NewRecord(users)
	user.Set("name", p.Name)
	user.Set("email", p.Email)
	user.Set("language", p.Language)
	user.Set("role", role)
	user.Set("teamId", team.Id)
	user.Set("avatarUrl", p.AvatarURL)
	user.Set("lastActiveAt", now)
	user.Set("lastActiveIp", ip)
	if err := tx.Save(user); err != nil {
		return nil, false, err
	}
	if err := createUserAuthentication(tx, user.Id, provider.Id, p); err != nil {
		return nil, false, err
	}
	return user, true, nil
}

func createUserAuthentication(tx core.App, userID, providerID string, p Profile) error {
	c, err := tx.FindCollectionByNameOrId("user_authentications")
	if err != nil {
		return err
	}
	r := core.NewRecord(c)
	r.Set("userId", userID)
	r.Set("authenticationProviderId", providerID)
	r.Set("providerId", p.Subject)
	setTokens(r, p)
	return tx.Save(r)
}

// setTokens keeps the provider's tokens on the workspace's authentication,
// as Outline uses them later (eg group sync). PocketBase itself does not
// store them.
func setTokens(r *core.Record, p Profile) {
	r.Set("accessToken", p.AccessToken)
	r.Set("refreshToken", p.RefreshToken)
	r.Set("scopes", p.Scopes)
	if !p.Expiry.IsZero() {
		r.Set("expiresAt", p.Expiry)
	}
}

// linkAccount finds or creates the PocketBase account for a workspace user,
// and links the provider identity to it in _externalAuths.
func linkAccount(tx core.App, user *core.Record, p Profile) (*core.Record, error) {
	accounts, err := tx.FindCollectionByNameOrId("accounts")
	if err != nil {
		return nil, err
	}

	external, err := tx.FindFirstExternalAuthByExpr(dbx.HashExp{
		"collectionRef": accounts.Id,
		"provider":      p.Provider,
		"providerId":    p.Subject,
	})
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}

	var account *core.Record
	switch {
	case external != nil:
		account, err = tx.FindRecordById(accounts, external.RecordRef())
	case user.GetString("accountId") != "":
		account, err = tx.FindRecordById(accounts, user.GetString("accountId"))
	case p.EmailVerified && p.Email != "":
		account, err = tx.FindAuthRecordByEmail(accounts, p.Email)
		if errors.Is(err, sql.ErrNoRows) {
			account, err = nil, nil
		}
	}
	if err != nil {
		return nil, err
	}

	if linked := user.GetString("accountId"); linked != "" && account != nil && linked != account.Id {
		// The identity belongs to one account and the workspace user to
		// another. Refuse rather than merge the two silently.
		return nil, errInvalidAuthentication("This sign-in is linked to a different account")
	}

	if account == nil {
		account = core.NewRecord(accounts)
		if p.EmailVerified {
			account.SetEmail(p.Email)
			account.SetVerified(true)
		}
		account.SetRandomPassword()
	}
	account.Set("name", p.Name)
	if p.AvatarURL != "" {
		account.Set("avatarUrl", p.AvatarURL)
	}
	if account.Email() == "" && p.EmailVerified {
		account.SetEmail(p.Email)
		account.SetVerified(true)
	}
	if err := tx.Save(account); err != nil {
		return nil, err
	}

	if external == nil {
		external = core.NewExternalAuth(tx)
		external.SetCollectionRef(accounts.Id)
		external.SetRecordRef(account.Id)
		external.SetProvider(p.Provider)
		external.SetProviderId(p.Subject)
		if err := tx.Save(external); err != nil {
			return nil, err
		}
	}

	if user.GetString("accountId") != account.Id {
		user.Set("accountId", account.Id)
		if err := tx.Save(user); err != nil {
			if strings.Contains(err.Error(), "UNIQUE") || strings.Contains(err.Error(), "unique") {
				return nil, errInvalidAuthentication("This account already has a user in this workspace")
			}
			return nil, err
		}
	}
	return account, nil
}

func teamFromExistingUsers(tx core.App, email string) (string, error) {
	var teamIDs []string
	err := tx.RecordQuery("users").
		Select("DISTINCT users.teamId").
		InnerJoin("teams", dbx.NewExp("teams.id = users.teamId AND teams.deletedAt = ''")).
		AndWhere(dbx.HashExp{"users.deletedAt": ""}).
		AndWhere(dbx.NewExp("LOWER(users.email) = {:email}", dbx.Params{"email": strings.ToLower(email)})).
		Column(&teamIDs)
	if err != nil {
		return "", err
	}
	switch len(teamIDs) {
	case 0:
		return "", errGmailAccountCreation()
	case 1:
		return teamIDs[0], nil
	default:
		return "", errTeamDomainRequired()
	}
}

func findUserByEmail(tx core.App, teamID, email string) (*core.Record, error) {
	if email == "" {
		return nil, nil
	}
	user := &core.Record{}
	err := tx.RecordQuery("users").
		AndWhere(dbx.HashExp{"teamId": teamID, "deletedAt": ""}).
		AndWhere(dbx.NewExp("LOWER([[email]]) = {:email}", dbx.Params{"email": strings.ToLower(email)})).
		Limit(1).
		One(user)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return user, nil
}

func allowedDomains(tx core.App, teamID string) ([]string, error) {
	records, err := tx.FindAllRecords("team_domains", dbx.HashExp{"teamId": teamID})
	if err != nil {
		return nil, err
	}
	domains := make([]string, 0, len(records))
	for _, r := range records {
		domains = append(domains, strings.ToLower(r.GetString("name")))
	}
	return domains, nil
}

// isDomainAllowed is Team.isDomainAllowed: true when the workspace has no
// allowed domains, or the domain (or email's domain) is one of them.
func isDomainAllowed(tx core.App, teamID, domainOrEmail string) (bool, error) {
	domains, err := allowedDomains(tx, teamID)
	if err != nil {
		return false, err
	}
	return domainAllowedIn(domains, domainOrEmail), nil
}

func domainAllowedIn(domains []string, domainOrEmail string) bool {
	if len(domains) == 0 {
		return true
	}
	domain := domainOrEmail
	if i := strings.LastIndex(domainOrEmail, "@"); i >= 0 {
		domain = domainOrEmail[i+1:]
	}
	domain = strings.ToLower(domain)
	for _, d := range domains {
		if d == domain {
			return true
		}
	}
	return false
}

// availableSubdomain is Team.findAvailableSubdomain.
func availableSubdomain(tx core.App, subdomain string) (string, error) {
	candidate := subdomain
	for i := 1; ; i++ {
		var count int
		err := tx.RecordQuery("teams").
			Select("COUNT(*)").
			AndWhere(dbx.HashExp{"subdomain": candidate}).
			Row(&count)
		if err != nil {
			return "", err
		}
		if count == 0 {
			return candidate, nil
		}
		candidate = fmt.Sprintf("%s%d", subdomain, i)
	}
}

// slugifyDomain is shared/utils/domains.ts slugifyDomain.
func slugifyDomain(domain string) string {
	parts := strings.Split(domain, ".")
	if len(parts) <= 1 {
		return ""
	}
	return strings.Join(parts[:len(parts)-1], "-")
}
