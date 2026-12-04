package pgimport

import (
	"fmt"
	"strings"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/ozzo-validation/v4/is"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/list"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/security"
	"golang.org/x/crypto/bcrypt"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
)

// workspaceUser is a user record that is not deleted.
type workspaceUser struct {
	ID        string `db:"id"`
	TeamID    string `db:"teamId"`
	Email     string `db:"email"`
	Name      string `db:"name"`
	AvatarURL string `db:"avatarUrl"`
}

// identity is a user's sign-in with a provider: the provider's name, such as
// "google", and the person's subject at that provider.
type identity struct {
	UserID   string `db:"userId"`
	Provider string `db:"provider"`
	Subject  string `db:"subject"`
}

func (i identity) key() string { return i.Provider + "\x00" + i.Subject }

// accountPlan is an account to create and what links to it.
type accountPlan struct {
	Email      string
	Name       string
	AvatarURL  string
	Users      []string
	Identities []identity
	teams      map[string]bool

	// providers holds, by provider name, the one subject the account links:
	// PocketBase's _externalAuths allows a single identity per provider and
	// account (idx_externalAuths_record_provider).
	providers map[string]string
}

// conflict returns the provider of ids that the account already holds with
// another subject, or "" when ids fit the account.
func (a *accountPlan) conflict(ids []identity) string {
	for _, id := range ids {
		if subject, ok := a.providers[id.Provider]; ok && subject != id.Subject {
			return id.Provider
		}
	}
	return ""
}

// planAccounts groups workspace users into accounts, the way internal/auth
// links them at sign-in: users who share an email (ignoring case) or a
// provider identity are one person. users must be ordered most recently
// active first; an account takes its name, avatar and email from its most
// recent user.
//
// An account has at most one user per workspace and one identity per
// provider. When a user cannot join the account of the people it shares an
// email or identity with, because the account already has a user in its
// workspace or another identity of one of its providers (such as a Slack
// user of another Slack workspace), the user gets an account of its own
// with no email, as the email belongs to the first. A user with no email
// and no identity gets no account; one is made at its first sign-in.
func planAccounts(users []workspaceUser, identities []identity) ([]*accountPlan, []string) {
	parent := make([]int, len(users))
	for i := range parent {
		parent[i] = i
	}
	var find func(int) int
	find = func(i int) int {
		if parent[i] != i {
			parent[i] = find(parent[i])
		}
		return parent[i]
	}
	union := func(a, b int) {
		// Keep the most recent user as the root, so components are
		// visited in the order of their most recent user.
		ra, rb := find(a), find(b)
		if ra > rb {
			ra, rb = rb, ra
		}
		parent[rb] = ra
	}

	index := make(map[string]int, len(users))
	byEmail := map[string]int{}
	for i, u := range users {
		index[u.ID] = i
		if u.Email == "" {
			continue
		}
		email := strings.ToLower(u.Email)
		if first, ok := byEmail[email]; ok {
			union(first, i)
		} else {
			byEmail[email] = i
		}
	}
	identitiesOf := make([][]identity, len(users))
	byIdentity := map[string]int{}
	for _, id := range identities {
		i, ok := index[id.UserID]
		if !ok {
			continue
		}
		identitiesOf[i] = append(identitiesOf[i], id)
		if first, ok := byIdentity[id.key()]; ok {
			union(first, i)
		} else {
			byIdentity[id.key()] = i
		}
	}

	var warnings []string
	var plans []*accountPlan
	accountOf := make([]*accountPlan, len(users))
	components := map[int][]*accountPlan{}
	for i, u := range users {
		if u.Email == "" && len(identitiesOf[i]) == 0 {
			continue
		}
		root := find(i)
		var account *accountPlan
		conflictingProvider := ""
		for _, a := range components[root] {
			if a.teams[u.TeamID] {
				continue
			}
			if p := a.conflict(identitiesOf[i]); p != "" {
				conflictingProvider = p
				continue
			}
			account = a
			break
		}
		if account == nil {
			account = &accountPlan{Name: u.Name, AvatarURL: u.AvatarURL, teams: map[string]bool{}, providers: map[string]string{}}
			if len(components[root]) > 0 {
				if conflictingProvider != "" {
					warnings = append(warnings, fmt.Sprintf(
						"user %s shares an email or sign-in with a user who has another %s sign-in; it gets an account of its own, without email", u.ID, conflictingProvider))
				} else {
					warnings = append(warnings, fmt.Sprintf(
						"user %s shares an email or sign-in with another user of workspace %s; it gets an account of its own, without email", u.ID, u.TeamID))
				}
			}
			components[root] = append(components[root], account)
			plans = append(plans, account)
		}
		if account.Email == "" && len(components[root]) == 1 {
			account.Email = u.Email
		}
		account.teams[u.TeamID] = true
		account.Users = append(account.Users, u.ID)
		for _, id := range identitiesOf[i] {
			if _, ok := account.providers[id.Provider]; !ok {
				account.providers[id.Provider] = id.Subject
			}
		}
		accountOf[i] = account
	}

	linked := map[string]*accountPlan{}
	for _, id := range identities {
		i, ok := index[id.UserID]
		if !ok {
			continue
		}
		account := accountOf[i]
		if first, ok := linked[id.key()]; ok {
			if first != account {
				warnings = append(warnings, fmt.Sprintf(
					"%s sign-in %s is used by users in more than one account; it stays linked to the account of the most recent one, not user %s", id.Provider, id.Subject, id.UserID))
			}
			continue
		}

		// Only a user with two identities of one provider gets here with
		// another subject: the account can link just one of them.
		if subject := account.providers[id.Provider]; subject != id.Subject {
			warnings = append(warnings, fmt.Sprintf(
				"user %s has more than one %s sign-in; only %s is linked, not %s", id.UserID, id.Provider, subject, id.Subject))
			continue
		}
		linked[id.key()] = account
		account.Identities = append(account.Identities, id)
	}
	return plans, warnings
}

// importAccounts creates the accounts that sign-in links workspace users to
// (see internal/auth), with their provider identities in _externalAuths,
// and sets users.accountId.
func importAccounts(tx core.App, r *Report) error {
	var users []workspaceUser
	err := tx.DB().NewQuery(`SELECT id, teamId, email, name, avatarUrl FROM users
		WHERE deletedAt = '' ORDER BY lastActiveAt DESC, updatedAt DESC, id`).All(&users)
	if err != nil {
		return err
	}
	var identities []identity
	err = tx.DB().NewQuery(`SELECT ua.userId, ap.name AS provider, ua.providerId AS subject
		FROM user_authentications ua
		JOIN authentication_providers ap ON ap.id = ua.authenticationProviderId
		ORDER BY ua.updatedAt DESC, ua.id`).All(&identities)
	if err != nil {
		return err
	}

	plans, warnings := planAccounts(users, identities)
	r.Warnings = append(r.Warnings, warnings...)

	accounts, err := tx.FindCollectionByNameOrId(auth.AccountsCollection)
	if err != nil {
		return err
	}
	password, err := unusablePassword()
	if err != nil {
		return err
	}
	for _, p := range plans {
		account := core.NewRecord(accounts)
		account.Set("name", clip(accounts, "name", p.Name))
		account.Set("avatarUrl", p.AvatarURL)

		// Accounts are saved with validation, which Outline's values did not
		// all go through: an email PocketBase rejects would stop the import.
		if p.Email != "" {
			if err := is.EmailFormat.Validate(p.Email); err != nil {
				r.Warnings = append(r.Warnings, fmt.Sprintf(
					"the email of user %s is not one PocketBase accepts; its account has no email", p.Users[0]))
			} else {
				account.SetEmail(p.Email)
				account.SetVerified(true)
			}
		}
		account.SetRaw(core.FieldNamePassword, &core.PasswordFieldValue{Hash: password})
		if err := tx.Save(account); err != nil {
			return fmt.Errorf("account for user %s: %w", p.Users[0], err)
		}
		for _, id := range p.Identities {
			external := core.NewExternalAuth(tx)
			external.SetCollectionRef(accounts.Id)
			external.SetRecordRef(account.Id)
			external.SetProvider(id.Provider)
			external.SetProviderId(id.Subject)
			if err := tx.Save(external); err != nil {
				return fmt.Errorf("%s identity of user %s: %w", id.Provider, id.UserID, err)
			}
		}

		// A plain update, so the users keep their updatedAt.
		_, err := tx.DB().Update("users", dbx.Params{"accountId": account.Id}, dbx.In("id", list.ToInterfaceSlice(p.Users)...)).Execute()
		if err != nil {
			return err
		}
		r.Accounts++
		r.ExternalAuths += len(p.Identities)
		r.LinkedUsers += len(p.Users)
	}
	return nil
}

// clip shortens value to the maximum length of the collection's text field,
// as users' values have no such limit in Postgres.
func clip(c *core.Collection, field, value string) string {
	f, ok := c.Fields.GetByName(field).(*core.TextField)
	if !ok || f.Max <= 0 {
		return value
	}
	if runes := []rune(value); len(runes) > f.Max {
		return string(runes[:f.Max])
	}
	return value
}

// unusablePassword returns the password hash of imported accounts: the
// bcrypt hash of a random secret that is thrown away. Accounts never sign in
// with a password (password auth is off), but PocketBase requires one. All
// accounts share the hash, and the minimum bcrypt cost is enough: the cost
// only slows down guessing a weak password, and nobody knows this one, which
// has over 300 bits of entropy.
func unusablePassword() (string, error) {
	hash, err := bcrypt.GenerateFromPassword([]byte(security.RandomString(64)), bcrypt.MinCost)
	return string(hash), err
}
