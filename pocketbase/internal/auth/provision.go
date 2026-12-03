package auth

import (
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/milesibastos/outline/pocketbase/records"
	"github.com/pocketbase/dbx"
	validation "github.com/pocketbase/ozzo-validation/v4"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/security"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/groupsync"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
)

// Profile is what a sign-in provider tells us about the person signing in,
// already shaped the way Outline's accountProvisioner expects it.
type Profile struct {
	// Provider is the provider name, eg "google" or "oidc". It is both the
	// PocketBase OAuth2 provider and Outline's authentication_providers.name.
	Provider string
	// ProviderDisplayName names the provider in messages, eg "Google".
	ProviderDisplayName string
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
	// TeamName, Subdomain and TeamAvatarURL are used when the sign-in
	// creates a workspace.
	TeamName      string
	Subdomain     string
	TeamAvatarURL string

	AccessToken  string
	RefreshToken string
	Expiry       time.Time
	Scopes       []string
}

// Result is the outcome of a successful sign-in.
type Result struct {
	Account *core.Record
	User    *core.Record
	Team    *core.Record

	// Welcome is set when the workspace should get the onboarding
	// collection (provisionFirstCollection in accountProvisioner.ts).
	Welcome bool
}

// Provision applies Outline's workspace rules to a sign-in and returns the
// workspace user plus the PocketBase account the session is issued for. It is
// a port of server/commands/accountProvisioner.ts (teamProvisioner and
// userProvisioner), with one addition: the user is linked to an account.
// Nothing is written when the sign-in is refused.
//
// teamID is the workspace the request came from, if one could be resolved.
//
// With q, it records the sign-in's events and queues the copy of an
// existing user's avatar (see Queue).
func Provision(app core.App, cfg Config, q Queue, teamID string, p Profile, ip string) (*Result, error) {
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

		team, provider, isNewTeam, err := provisionTeam(tx, cfg.CloudHosted, teamID, p)
		emailMatchOnly := false
		if err != nil {
			// As in accountProvisioner.ts, a provider that allows it can
			// still sign in to the workspace by matching the email alone,
			// eg a personal Gmail account invited to a Google Workspace.
			var authErr *Error
			if teamID == "" || !providers[p.Provider].allowEmailMatch ||
				!errors.As(err, &authErr) || authErr.ID != "invalid_authentication" {
				return err
			}
			team, provider, err = teamProvider(tx, teamID, p.Provider)
			if err != nil {
				return err
			}
			if provider == nil {
				return authErr
			}
			emailMatchOnly = true
		}
		if !provider.GetBool("enabled") {
			return errProviderDisabled()
		}
		if !team.GetDateTime("suspendedAt").IsZero() {
			return errTeamSuspended()
		}

		user, isNewUser, isInvite, err := provisionUser(tx, cfg, team, provider, p, isNewTeam, emailMatchOnly, ip)
		if err != nil {
			return err
		}
		if !user.GetDateTime("suspendedAt").IsZero() {
			return errUserSuspended()
		}

		account, err := linkAccount(tx, user, p)
		if err != nil {
			return err
		}

		s := signIn{user: user, team: team, ip: ip, service: p.Provider, newTeam: isNewTeam, newUser: isNewUser, invite: isInvite}
		if err := cfg.record(tx, publisherOf(q), s); err != nil {
			return err
		}

		// userProvisioner copies an existing user's avatar from the
		// provider, unless they chose their own. A new user's is copied on
		// users.create.
		if q != nil && !isNewUser && p.AvatarURL != "" && !userFlag(user, flagAvatarUpdated) {
			err := q.EnqueueWith(tx, uploadUserAvatarTask, map[string]any{"userId": user.Id, "avatarUrl": p.AvatarURL},
				jobs.Options{Key: avatarCopyKey(user.Id, p.AvatarURL)})
			if err != nil {
				return err
			}
		}

		if q != nil && !emailMatchOnly && p.AccessToken != "" && groupsync.Enabled(provider) {
			if err := scheduleGroupSync(tx, q, user, provider, p.Subject); err != nil {
				return err
			}
		}

		// A user new to the workspace (just created, or an invite signing in
		// for the first time) gets the onboarding collection when the
		// workspace has no shared collection: always for a new workspace.
		welcome := false
		if isNewUser || isInvite {
			shared, err := tx.CountRecords("collections", dbx.HashExp{"teamId": team.Id, "ownerId": "", "deletedAt": ""})
			if err != nil {
				return err
			}
			welcome = shared == 0
		}
		result = &Result{Account: account, User: user, Team: team, Welcome: welcome}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// scheduleGroupSync queues SyncUserGroupsTask for the authentication the
// sign-in recorded, as accountProvisioner does when group sync is on for
// the provider.
func scheduleGroupSync(tx core.App, q Queue, user, provider *core.Record, subject string) error {
	authentication, err := tx.FindFirstRecordByFilter("user_authentications",
		"userId = {:user} && authenticationProviderId = {:provider} && providerId = {:subject}",
		dbx.Params{"user": user.Id, "provider": provider.Id, "subject": subject})
	if err != nil {
		return err
	}
	return q.EnqueueWith(tx, groupsync.Task, groupsync.Props{UserAuthenticationID: authentication.Id}, jobs.Options{})
}

// provisionTeam is teamProvisioner.ts.
func provisionTeam(tx core.App, cloudHosted bool, teamID string, p Profile) (team, provider *core.Record, isNew bool, err error) {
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
	if len(found) > 0 {
		provider = found[0]
		team, err = tx.FindRecordById("teams", provider.GetString("teamId"))
		return team, provider, false, err
	}

	_, err = tx.FindFirstRecordByFilter("authentication_providers", filter+" && teamId.deletedAt != ''", params)
	if err == nil {
		return nil, nil, false, errTeamPendingDeletion()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, nil, false, err
	}

	if teamID != "" {
		// A workspace exists but has not seen this provider before. When
		// cloud hosted that is refused.
		if cloudHosted {
			tx.Logger().Error("Authentication provider does not exist for team",
				"provider", p.Provider, "providerId", p.ProviderID, "teamId", teamID)
			return nil, nil, false, errInvalidAuthentication("")
		}

		// In a self-hosted deployment the provider is connected to it when
		// the domain is allowed.
		team, err = tx.FindRecordById("teams", teamID)
		if err != nil {
			return nil, nil, false, err
		}
		if p.Domain == "" {
			return nil, nil, false, errInvalidAuthentication("")
		}
		domains, err := AllowedDomains(tx, team.Id)
		if err != nil {
			return nil, nil, false, err
		}
		if !domainAllowedIn(domains, p.Domain) {
			return nil, nil, false, errDomainNotAllowed()
		}
		provider, err = createProvider(tx, team.Id, p)
		return team, provider, false, err
	}

	// No workspace yet: create one with this provider.
	subdomain, err := availableSubdomain(tx, p.Subdomain, cloudHosted)
	if err != nil {
		return nil, nil, false, err
	}
	team, err = records.NewIn(tx, "teams")
	if err != nil {
		return nil, nil, false, err
	}
	name := p.TeamName
	if name == "" {
		name = "Wiki"
	}
	team.Load(map[string]any{
		"name":                   name,
		"subdomain":              subdomain,
		"avatarUrl":              teamAvatarURL(p.TeamAvatarURL),
		"defaultUserRole":        "member",
		"sharing":                true,
		"documentEmbeds":         true,
		"guestSignin":            true,
		"memberCollectionCreate": true,
		"memberTeamCreate":       true,
		"passkeysEnabled":        true,
	})
	if err := tx.Save(team); err != nil {
		return nil, nil, false, err
	}
	provider, err = createProvider(tx, team.Id, p)
	return team, provider, true, err
}

// teamAvatarURL is teamCreator's avatar check: only a remote URL is kept,
// as AvatarProcessor copies it into file storage.
func teamAvatarURL(url string) string {
	if !strings.HasPrefix(url, "http") {
		return ""
	}
	return url
}

// teamProvider finds a workspace's provider by name alone, preferring an
// enabled one, for a sign-in that matches by email. It returns nil when the
// workspace has none or is deleted.
func teamProvider(tx core.App, teamID, name string) (team, provider *core.Record, err error) {
	found, err := tx.FindRecordsByFilter("authentication_providers",
		"name = {:name} && teamId = {:teamId} && teamId.deletedAt = ''", "-enabled", 1, 0,
		dbx.Params{"name": name, "teamId": teamID})
	if err != nil || len(found) == 0 {
		return nil, nil, err
	}
	team, err = tx.FindRecordById("teams", teamID)
	return team, found[0], err
}

func createProvider(tx core.App, teamID string, p Profile) (*core.Record, error) {
	r, err := records.NewIn(tx, "authentication_providers")
	if err != nil {
		return nil, err
	}
	r.Load(map[string]any{
		"name":       p.Provider,
		"providerId": p.ProviderID,
		"teamId":     teamID,
	})
	return r, tx.Save(r)
}

// resolveOIDCProviderID is plugins/oidc/server/auth/resolveProviderId.ts:
// a workspace has a single OIDC provider whose id follows the configured
// host. It prefers the provider stored under the host, then under the email
// domain, then any.
func resolveOIDCProviderID(tx core.App, teamID, hostname, domain string) (string, error) {
	found, err := tx.FindAllRecords("authentication_providers", dbx.HashExp{"name": "oidc", "teamId": teamID})
	if err != nil {
		return "", err
	}
	if len(found) == 0 {
		return hostname, nil
	}
	existing := found[0]
	for _, id := range []string{hostname, domain} {
		if i := slices.IndexFunc(found, func(r *core.Record) bool { return r.GetString("providerId") == id }); i >= 0 {
			existing = found[i]
			break
		}
	}
	previous := existing.GetString("providerId")
	if previous == hostname {
		return hostname, nil
	}
	existing.Set("providerId", hostname)
	if err := tx.Save(existing); err != nil {
		tx.Logger().Warn("Could not update OIDC authentication provider identifier",
			"providerId", previous, "hostname", hostname, "error", err)
		return previous, nil
	}
	return hostname, nil
}

// provisionUser is userProvisioner.ts. It returns the workspace user with
// its sign-in recorded. With emailMatchOnly the user is matched by email
// alone and no authentication is recorded.
// It also reports whether the user is new, and whether this is an invited
// user's first sign-in.
func provisionUser(tx core.App, cfg Config, team, provider *core.Record, p Profile, isNewTeam, emailMatchOnly bool, ip string) (user *core.Record, isNew, isInvite bool, err error) {
	signedIn := signedInFields(ip)

	// Someone has signed in with this identity before. External ids are only
	// unique within one kind of provider, so match on the provider name too.
	var auth *core.Record
	if !emailMatchOnly {
		var err error
		auth, err = tx.FindFirstRecordByFilter("user_authentications",
			"providerId = {:subject} && userId.teamId = {:teamId} && authenticationProviderId.name = {:name}",
			dbx.Params{"subject": p.Subject, "teamId": team.Id, "name": p.Provider})
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, false, false, err
		}
	}
	if auth != nil {
		user, err := tx.FindRecordById("users", auth.GetString("userId"))
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, false, false, err
		}
		if user != nil && user.GetDateTime("deletedAt").IsZero() {
			// The provider moved (eg a new Google Workspace domain):
			// migrate the authentication to the provider in use.
			auth.Set("authenticationProviderId", provider.Id)
			setTokens(auth, p)
			if err := tx.Save(auth); err != nil {
				return nil, false, false, err
			}
			if p.EmailVerified {
				user.Set("email", p.Email)
			}
			user.Load(signedIn)
			return user, false, false, tx.Save(user)
		}

		// The user was deleted: drop the stale authentication and carry on
		// as a new sign-in (outline/outline#2022).
		if err := tx.Delete(auth); err != nil {
			return nil, false, false, err
		}
	}

	// A user may exist without an authentication: an invite, or a user who
	// signed in with another provider before.
	user, err = findUserByEmail(tx, team.Id, p.Email)
	if err != nil {
		return nil, false, false, err
	}
	domains, err := AllowedDomains(tx, team.Id)
	if err != nil {
		return nil, false, false, err
	}

	// Unverified emails cannot match an existing user or pass allowed domains.
	if !p.EmailVerified && (user != nil || len(domains) > 0) {
		return nil, false, false, errInvalidAuthentication(fmt.Sprintf(
			"Your email address has not been verified by %s. Please verify your email and try signing in again.",
			p.ProviderDisplayName))
	}

	// Matching by email alone needs an existing user or allowed domains.
	if emailMatchOnly && user == nil && len(domains) == 0 {
		return nil, false, false, errInvalidAuthentication("No matching user for email or allowed domain")
	}

	if user != nil {
		// An invite is a user who never signed in (User.isInvited).
		isInvite = user.GetDateTime("lastActiveAt").IsZero()
	} else {
		// An entirely new user.
		isNew = true
		if team.GetBool("inviteRequired") {
			tx.Logger().Info("Sign in without invitation", "teamId", team.Id, "email", p.Email)
			return nil, false, false, errInviteRequired()
		}
		if !domainAllowedIn(domains, p.Email) {
			return nil, false, false, errDomainNotAllowed()
		}
		role := team.GetString("defaultUserRole")
		if isNewTeam {
			role = "admin"
		} else if role == "" {
			role = "member"
		}
		language := p.Language
		if language == "" {
			language = cfg.DefaultLanguage
		}
		if user, err = records.NewIn(tx, "users"); err != nil {
			return nil, false, false, err
		}
		user.Load(map[string]any{
			"email":     p.Email,
			"language":  language,
			"role":      role,
			"teamId":    team.Id,
			"jwtSecret": security.RandomStringWithAlphabet(128, "0123456789abcdef"),
		})
	}

	user.Set("name", p.Name)
	if p.AvatarURL != "" {
		user.Set("avatarUrl", p.AvatarURL)
	}
	user.Load(signedIn)
	if err := tx.Save(user); err != nil {
		return nil, false, false, err
	}
	if emailMatchOnly {
		return user, isNew, isInvite, nil
	}

	if auth, err = records.NewIn(tx, "user_authentications"); err != nil {
		return nil, false, false, err
	}
	auth.Set("userId", user.Id)
	auth.Set("authenticationProviderId", provider.Id)
	auth.Set("providerId", p.Subject)
	setTokens(auth, p)
	return user, isNew, isInvite, tx.Save(auth)
}

// signedInFields are the user fields a sign-in from ip updates
// (User.updateSignedIn).
func signedInFields(ip string) map[string]any {
	now := types.NowDateTime()
	return map[string]any{
		"lastActiveAt":   now,
		"lastActiveIp":   ip,
		"lastSignedInAt": now,
		"lastSignedInIp": ip,
	}
}

// setTokens keeps the provider's tokens on the workspace's authentication,
// as Outline uses them later (eg group sync). PocketBase itself does not
// store them. A new access token counts as a validation of the person's
// access (UserAuthentication's setValidated and updateValidated hooks).
func setTokens(r *core.Record, p Profile) {
	if r.IsNew() || r.GetString("accessToken") != p.AccessToken {
		r.Set("lastValidatedAt", types.NowDateTime())
	}
	r.Set("accessToken", p.AccessToken)

	// Providers often return a refresh token only when the person first
	// consents, so keep the stored one when none came back.
	if p.RefreshToken != "" {
		r.Set("refreshToken", p.RefreshToken)
	}
	r.Set("scopes", p.Scopes)
	if !p.Expiry.IsZero() {
		r.Set("expiresAt", p.Expiry)
	}
}

// signInUser signs an existing workspace user in without a provider
// identity, as the email link and passkeys do: it checks suspension,
// records the sign-in and returns the user's account, linking one when the
// user has none yet. emailVerified tells whether the sign-in proved the
// user's email, as only the email link or code does: that sign-in also
// accepts an invite, as email.ts records users.invite_accepted for a user
// who never signed in.
func signInUser(tx core.App, cfg Config, pub events.Publisher, user, team *core.Record, ip, provider string, emailVerified bool) (*core.Record, error) {
	if !team.GetDateTime("suspendedAt").IsZero() {
		return nil, errTeamSuspended()
	}
	if !user.GetDateTime("suspendedAt").IsZero() {
		return nil, errUserSuspended()
	}

	// Read before the sign-in sets lastActiveAt (User.isInvited).
	invite := emailVerified && user.GetDateTime("lastActiveAt").IsZero()
	user.Load(signedInFields(ip))
	if err := tx.Save(user); err != nil {
		return nil, err
	}
	if err := cfg.record(tx, pub, signIn{user: user, team: team, ip: ip, service: provider, invite: invite}); err != nil {
		return nil, err
	}
	return linkAccount(tx, user, Profile{
		Provider:      provider,
		Email:         user.GetString("email"),
		EmailVerified: emailVerified,
		Name:          user.GetString("name"),
		AvatarURL:     user.GetString("avatarUrl"),
	})
}

// linkAccount finds or creates the PocketBase account for a workspace user,
// and links the provider identity to it in _externalAuths.
func linkAccount(tx core.App, user *core.Record, p Profile) (*core.Record, error) {
	accounts, err := tx.FindCachedCollectionByNameOrId(AccountsCollection)
	if err != nil {
		return nil, err
	}

	// A sign-in without a provider identity, such as an email link, has no
	// Subject and is linked through the user or the email alone.
	var external *core.ExternalAuth
	if p.Subject != "" {
		external, err = tx.FindFirstExternalAuthByExpr(dbx.HashExp{
			"collectionRef": accounts.Id,
			"provider":      p.Provider,
			"providerId":    p.Subject,
		})
		if errors.Is(err, sql.ErrNoRows) {
			err = nil
		}
		if err != nil {
			return nil, err
		}
	}

	linked := user.GetString("accountId")
	var account *core.Record
	switch {
	case external != nil:
		account, err = tx.FindRecordById(accounts, external.RecordRef())
	case linked != "":
		account, err = tx.FindRecordById(accounts, linked)
	case p.EmailVerified && p.Email != "":
		account, err = tx.FindAuthRecordByEmail(accounts, p.Email)
		if errors.Is(err, sql.ErrNoRows) {
			account, err = nil, nil
		}
	}
	if err != nil {
		return nil, err
	}

	if linked != "" && account != nil && linked != account.Id {
		// The identity belongs to one account and the workspace user to
		// another. Refuse rather than merge the two silently.
		return nil, errInvalidAuthentication("This sign-in is linked to a different account")
	}

	if account == nil {
		account = core.NewRecord(accounts)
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

	if external == nil && p.Subject != "" {
		// An account links one identity per provider, but a person can have
		// several, eg a Slack user in each Slack workspace. Only the first is
		// linked; the workspace's user_authentications still records this one.
		held, err := tx.FindFirstExternalAuthByExpr(dbx.HashExp{
			"collectionRef": accounts.Id,
			"recordRef":     account.Id,
			"provider":      p.Provider,
		})
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if held == nil {
			external = core.NewExternalAuth(tx)
			external.SetCollectionRef(accounts.Id)
			external.SetRecordRef(account.Id)
			external.SetProvider(p.Provider)
			external.SetProviderId(p.Subject)
			if err := tx.Save(external); err != nil {
				return nil, err
			}
		}
	}

	if linked != account.Id {
		user.Set("accountId", account.Id)
		if err := tx.Save(user); err != nil {
			var errs validation.Errors
			if errors.As(err, &errs) && errs["accountId"] != nil {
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

// findUserByEmail finds a workspace's user by email, ignoring case. It
// returns nil when there is none.
func findUserByEmail(tx core.App, teamID, email string) (*core.Record, error) {
	if email == "" {
		return nil, nil
	}
	user, err := tx.FindFirstRecordByFilter("users",
		"teamId = {:teamId} && deletedAt = '' && email:lower = {:email}",
		dbx.Params{"teamId": teamID, "email": strings.ToLower(email)})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return user, err
}

// domainAllowedIn is Team.isDomainAllowed: true when the workspace has no
// allowed domains, or the domain (or email's domain) is one of them.
func domainAllowedIn(domains []string, domainOrEmail string) bool {
	if len(domains) == 0 {
		return true
	}

	// Lowercase both sides rather than strings.EqualFold, whose Unicode case
	// folding would also let "ſ" match an allowed "s".
	domain := strings.ToLower(domainOrEmail[strings.LastIndex(domainOrEmail, "@")+1:])
	return slices.ContainsFunc(domains, func(d string) bool { return strings.ToLower(d) == domain })
}

// availableSubdomain is Team.findAvailableSubdomain: the requested subdomain
// made valid, capped in length, with a number added while it is taken.
func availableSubdomain(tx core.App, requested string, cloudHosted bool) (string, error) {
	base := normalizeSubdomain(requested)
	maxLength := 255
	if cloudHosted {
		maxLength = 32
	}
	withSuffix := func(suffix string) string {
		trimmed := base
		if len(trimmed) > maxLength-len(suffix) {
			trimmed = trimmed[:maxLength-len(suffix)]
		}
		return strings.TrimRight(trimmed, "-") + suffix
	}

	candidate := withSuffix("")
	for i := 1; ; i++ {
		taken, err := tx.CountRecords("teams", dbx.HashExp{"subdomain": candidate})
		if err != nil {
			return "", err
		}
		if taken == 0 {
			return candidate, nil
		}
		candidate = withSuffix(strconv.Itoa(i))
	}
}

// emailDomain is the part of an email after the "@", or "" when there is none.
func emailDomain(email string) string {
	at := strings.LastIndex(email, "@")
	if at <= 0 {
		return ""
	}
	return strings.ToLower(email[at+1:])
}

// slugifyDomain is shared/utils/domains.ts slugifyDomain.
func slugifyDomain(domain string) string {
	parts := strings.Split(domain, ".")
	if len(parts) <= 1 {
		return ""
	}
	return strings.Join(parts[:len(parts)-1], "-")
}
