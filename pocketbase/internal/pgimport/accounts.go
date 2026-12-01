package pgimport

import (
	"fmt"
	"strings"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/security"
	"golang.org/x/crypto/bcrypt"
)

// accountsCollection is the auth collection of sign-in identities, from
// migrations/1764700000_accounts.go.
const accountsCollection = "accounts"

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
}

// planAccounts groups workspace users into accounts, the way internal/auth
// links them at sign-in: users who share an email (ignoring case) or a
// provider identity are one person. users must be ordered most recently
// active first; an account takes its name, avatar and email from its most
// recent user.
//
// An account has at most one user per workspace. When two users of a
// workspace would share one, the less recent gets an account of its own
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
	hasIdentity := make([]bool, len(users))
	byIdentity := map[string]int{}
	for _, id := range identities {
		i, ok := index[id.UserID]
		if !ok {
			continue
		}
		hasIdentity[i] = true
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
		if u.Email == "" && !hasIdentity[i] {
			continue
		}
		root := find(i)
		var account *accountPlan
		for _, a := range components[root] {
			if !a.teams[u.TeamID] {
				account = a
				break
			}
		}
		if account == nil {
			account = &accountPlan{Name: u.Name, AvatarURL: u.AvatarURL, teams: map[string]bool{}}
			if len(components[root]) > 0 {
				warnings = append(warnings, fmt.Sprintf(
					"user %s shares an email or sign-in with another user of workspace %s; it gets an account of its own, without email", u.ID, u.TeamID))
			}
			components[root] = append(components[root], account)
			plans = append(plans, account)
		}
		if account.Email == "" && len(components[root]) == 1 {
			account.Email = u.Email
		}
		account.teams[u.TeamID] = true
		account.Users = append(account.Users, u.ID)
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

	accounts, err := tx.FindCollectionByNameOrId(accountsCollection)
	if err != nil {
		return err
	}
	records := make([]*core.Record, len(plans))
	for i, p := range plans {
		record := core.NewRecord(accounts)
		record.Set("name", p.Name)
		record.Set("avatarUrl", p.AvatarURL)
		if p.Email != "" {
			record.SetEmail(p.Email)
			record.SetVerified(true)
		}
		password, err := unusablePassword()
		if err != nil {
			return err
		}
		record.SetRaw(core.FieldNamePassword, password)
		records[i] = record
	}

	for i, p := range plans {
		account := records[i]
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
		_, err := tx.DB().Update("users", dbx.Params{"accountId": account.Id}, dbx.In("id", toAny(p.Users)...)).Execute()
		if err != nil {
			return err
		}
		r.Accounts++
		r.ExternalAuths += len(p.Identities)
		r.LinkedUsers += len(p.Users)
	}
	return nil
}

func toAny(values []string) []any {
	out := make([]any, len(values))
	for i, v := range values {
		out[i] = v
	}
	return out
}

// unusablePassword returns the password of an imported account: the bcrypt
// hash of a random secret that is thrown away. Accounts never sign in with a
// password (password auth is off), but PocketBase requires one. The minimum
// bcrypt cost is enough, as the cost only slows down guessing a weak
// password and this one has over 300 bits of entropy, while the default
// cost would take minutes for a large workspace.
func unusablePassword() (*core.PasswordFieldValue, error) {
	hash, err := bcrypt.GenerateFromPassword([]byte(security.RandomString(64)), bcrypt.MinCost)
	if err != nil {
		return nil, err
	}
	return &core.PasswordFieldValue{Hash: string(hash)}, nil
}
