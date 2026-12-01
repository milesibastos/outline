package migrations

import (
	"github.com/pocketbase/pocketbase/core"
	m "github.com/pocketbase/pocketbase/migrations"
)

// The "accounts" auth collection holds sign-in identities: one record per
// person, keyed by a unique email, with their linked OAuth2 identities in
// PocketBase's _externalAuths. Outline's users stay a base collection with one
// record per workspace membership, linked to an account by users.accountId.
//
// PocketBase's own auth endpoints are switched off (authRule is nil): sign-in
// goes through internal/auth, which applies Outline's workspace rules before
// it issues an account token.
func init() {
	m.Register(func(app core.App) error {
		accounts := core.NewAuthCollection("accounts")
		accounts.AuthRule = nil
		accounts.ListRule = nil
		accounts.ViewRule = nil
		accounts.CreateRule = nil
		accounts.UpdateRule = nil
		accounts.DeleteRule = nil
		accounts.ManageRule = nil
		accounts.PasswordAuth.Enabled = false
		accounts.OAuth2.Enabled = true
		accounts.OTP.Enabled = false
		accounts.MFA.Enabled = false
		accounts.AuthAlert.Enabled = false
		// Outline's session cookie lasts three months.
		accounts.AuthToken.Duration = 90 * 24 * 60 * 60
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
		// An account has at most one user in each workspace.
		users.AddIndex("users_accountId_teamId_uk", true, "accountId, teamId", "accountId != ''")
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
