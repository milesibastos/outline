package migrations

import (
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	m "ganigeorgiev.com/pocketbase/pocketbase/migrations"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/dbutils"
)

// The "accounts" auth collection holds sign-in identities: one record per
// person, keyed by a unique email, with their linked OAuth2 identities in
// PocketBase's _externalAuths. Outline's users stay a base collection with one
// record per workspace membership, linked to an account by users.accountId.
//
// Sign-in goes through internal/auth, which applies Outline's workspace rules
// before it issues an account token, so PocketBase's own auth endpoints stay
// closed: no password or OAuth2 sign-in (the OAuth2 switch is off, while the
// provider settings stored on the collection are still used by
// internal/auth), and a nil authRule refuses any auth that remains. API rules
// are nil too, as with every Outline collection.
func init() {
	m.Register(func(app core.App) error {
		accounts := core.NewAuthCollection("accounts")
		accounts.AuthRule = nil
		accounts.PasswordAuth.Enabled = false
		accounts.OAuth2.Enabled = false
		accounts.AuthAlert.Enabled = false

		// Outline's session cookie lasts three months.
		accounts.AuthToken.Duration = 90 * 24 * 60 * 60

		// A provider may not verify the email, and an unverified email is
		// never stored on an account, so an account can have none.
		if email, ok := accounts.Fields.GetByName(core.FieldNameEmail).(*core.EmailField); ok {
			email.Required = false
		}

		// Emails are matched ignoring case, so one person signing in as
		// "Ada@acme.com" and as "ada@acme.com" keeps one account.
		if idx, ok := dbutils.FindSingleColumnUniqueIndex(accounts.Indexes, core.FieldNameEmail); ok {
			accounts.RemoveIndex(idx.IndexName)
		}
		accounts.AddIndex("idx_accounts_email", true, "`email` COLLATE NOCASE", "`email` != ''")
		accounts.Fields.Add(
			&core.TextField{Name: "name", Max: 255},
			&core.TextField{Name: "avatarUrl", Max: 4096},
		)
		if err := app.Save(accounts); err != nil {
			return err
		}

		users, err := app.FindCollectionByNameOrId("users")
		if err != nil {
			return err
		}
		users.Fields.Add(&core.RelationField{
			Name:         "accountId",
			CollectionId: accounts.Id,
			MaxSelect:    1,
		})

		// An account has at most one user in each workspace. Deleted users are
		// left out, so someone removed from a workspace can join it again.
		users.AddIndex("users_accountId_teamId_uk", true, "accountId, teamId", "accountId != '' AND deletedAt = ''")
		return app.Save(users)
	}, func(app core.App) error {
		users, err := app.FindCollectionByNameOrId("users")
		if err != nil {
			return err
		}
		users.RemoveIndex("users_accountId_teamId_uk")
		users.Fields.RemoveByName("accountId")
		if err := app.Save(users); err != nil {
			return err
		}
		accounts, err := app.FindCollectionByNameOrId("accounts")
		if err != nil {
			return err
		}
		return app.Delete(accounts)
	})
}
