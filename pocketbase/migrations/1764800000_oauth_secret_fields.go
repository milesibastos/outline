package migrations

import (
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	m "ganigeorgiev.com/pocketbase/pocketbase/migrations"
)

// This migration hides the OAuth provider's credentials and indexes
// authorization codes by hash.

// oauthSecretFields are the OAuth provider's credentials: the encrypted
// client secret and the hashes tokens are looked up by. Hidden fields stay
// out of PocketBase's record API and out of audit event changesets
// (internal/events), as Outline leaves blob and @SkipChangeset columns out.
var oauthSecretFields = map[string][]string{
	"oauth_clients":             {"clientSecret", "registrationAccessTokenHash"},
	"oauth_authentications":     {"accessTokenHash", "refreshTokenHash"},
	"oauth_authorization_codes": {"authorizationCodeHash", "codeChallenge"},
}

// oauthCodeHashIndex looks authorization codes up by hash, as each
// exchange finds and then consumes its code.
const oauthCodeHashIndex = "oauth_authorization_codes_authorizationCodeHash"

func init() {
	setHidden := func(hidden bool) func(app core.App) error {
		return func(app core.App) error {
			for name, fields := range oauthSecretFields {
				c, err := app.FindCollectionByNameOrId(name)
				if err != nil {
					return err
				}
				for _, f := range fields {
					c.Fields.GetByName(f).SetHidden(hidden)
				}
				if name == "oauth_authorization_codes" {
					if hidden {
						c.AddIndex(oauthCodeHashIndex, false, "`authorizationCodeHash`", "")
					} else {
						c.RemoveIndex(oauthCodeHashIndex)
					}
				}
				if err := app.Save(c); err != nil {
					return err
				}
			}
			return nil
		}
	}
	m.Register(setHidden(true), setHidden(false))
}
