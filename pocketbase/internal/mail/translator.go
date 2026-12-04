package mail

import (
	"cmp"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/env"
)

// Translator translates server strings outside emails, such as replies to
// Slack, as t(key, opts(user)) does in server/utils/i18n.ts.
type Translator struct {
	tr              *translations
	defaultLanguage string
}

// NewTranslator reads the translations from localesDir
// (shared/i18n/locales). Without it every string is the English key.
// defaultLanguage is the language of a user with none, "en_US" when empty.
func NewTranslator(localesDir, defaultLanguage string) *Translator {
	return &Translator{tr: newTranslations(localesDir), defaultLanguage: cmp.Or(defaultLanguage, "en_US")}
}

// TranslatorFromEnv finds the translations as ConfigFromEnv does, with
// DEFAULT_LANGUAGE.
func TranslatorFromEnv() *Translator {
	return NewTranslator(findLocalesDir(), env.Get("DEFAULT_LANGUAGE"))
}

// T translates key into the user's language, or the default language when
// user is nil or has none. vars are name, value pairs for the key's
// {{ name }} placeholders.
func (t *Translator) T(user *core.Record, key string, vars ...any) string {
	locale := t.defaultLanguage
	if user != nil {
		locale = cmp.Or(user.GetString("language"), locale)
	}
	return t.tr.T(locale, t.defaultLanguage, key, vars...)
}
