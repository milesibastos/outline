package auth_test

import (
	"errors"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// accountFixture is a user with an account and a linked identity.
type accountFixture struct {
	app       core.App
	team      *core.Record
	user      *core.Record
	accountID string
}

func setupAccount(t *testing.T) *accountFixture {
	t.Helper()
	app := testutil.App(t)
	auth.RegisterAccountCleanup(app)
	team := testutil.Team(t, app, "Acme")
	user := testutil.User(t, app, team, "ada@acme.com", "member")
	testutil.Session(t, app, user)

	accounts, err := app.FindCollectionByNameOrId(auth.AccountsCollection)
	if err != nil {
		t.Fatal(err)
	}
	external := core.NewExternalAuth(app)
	external.SetCollectionRef(accounts.Id)
	external.SetRecordRef(user.GetString("accountId"))
	external.SetProvider("google")
	external.SetProviderId("ada")
	if err := app.Save(external); err != nil {
		t.Fatal(err)
	}
	return &accountFixture{app: app, team: team, user: user, accountID: user.GetString("accountId")}
}

func (f *accountFixture) accountExists(t *testing.T) bool {
	t.Helper()
	_, err := f.app.FindRecordById(auth.AccountsCollection, f.accountID)
	return err == nil
}

func TestAccountCleanup(t *testing.T) {
	t.Run("deletes the account when its last user is deleted", func(t *testing.T) {
		f := setupAccount(t)
		testutil.Set(t, f.app, f.user, "name", "Ada Lovelace")
		if !f.accountExists(t) {
			t.Fatal("an update deleted the account")
		}

		testutil.Set(t, f.app, f.user, "deletedAt", types.NowDateTime())
		if f.accountExists(t) {
			t.Error("the account was kept")
		}
		if n := testutil.Count(t, f.app, core.CollectionNameExternalAuths, dbx.HashExp{"recordRef": f.accountID}); n != 0 {
			t.Errorf("%d linked identities left", n)
		}
	})

	t.Run("deletes the account a deleted user is unlinked from", func(t *testing.T) {
		f := setupAccount(t)
		user, err := f.app.FindRecordById("users", f.user.Id)
		if err != nil {
			t.Fatal(err)
		}
		user.Set("accountId", "")
		testutil.Set(t, f.app, user, "deletedAt", types.NowDateTime())
		if f.accountExists(t) {
			t.Error("the account was kept")
		}
	})

	t.Run("keeps the user when its account cannot be deleted", func(t *testing.T) {
		f := setupAccount(t)
		f.app.OnRecordDelete(auth.AccountsCollection).BindFunc(func(*core.RecordEvent) error {
			return errors.New("refused")
		})
		f.user.Set("deletedAt", types.NowDateTime())
		if err := f.app.Save(f.user); err == nil {
			t.Fatal("deleted the user")
		}
		user, err := f.app.FindRecordById("users", f.user.Id)
		if err != nil {
			t.Fatal(err)
		}
		if !user.GetDateTime("deletedAt").IsZero() {
			t.Error("deleted the user without its account")
		}
	})

	t.Run("deletes the account when its last user is destroyed", func(t *testing.T) {
		f := setupAccount(t)
		if err := f.app.Delete(f.user); err != nil {
			t.Fatal(err)
		}
		if f.accountExists(t) {
			t.Error("the account was kept")
		}
	})

	t.Run("keeps an account that another workspace uses", func(t *testing.T) {
		f := setupAccount(t)
		other := testutil.User(t, f.app, testutil.Team(t, f.app, "Other"), "ada@acme.com", "member")
		testutil.Set(t, f.app, other, "accountId", f.accountID)

		testutil.Set(t, f.app, f.user, "deletedAt", types.NowDateTime())
		if !f.accountExists(t) {
			t.Fatal("deleted an account in use")
		}

		// Until that user goes too.
		if err := f.app.Delete(other); err != nil {
			t.Fatal(err)
		}
		if f.accountExists(t) {
			t.Error("the account was kept")
		}
	})
}
