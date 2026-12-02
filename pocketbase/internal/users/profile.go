package users

import (
	"encoding/json"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	_ "time/tzdata" // timezones are checked on hosts without a zoneinfo database too
	"unicode/utf8"

	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
)

// locales are the languages of shared/utils/date.ts locales.
var locales = []string{
	"ca_ES", "cs_CZ", "da_DK", "de_DE", "el_GR", "en_GB", "en_US", "es_ES",
	"fa_IR", "fr_FR", "he_IL", "hu_HU", "id_ID", "it_IT", "ja_JP", "ko_KR",
	"nb_NO", "nl_NL", "pt_BR", "pt_PT", "pl_PL", "sv_SE", "tr_TR", "uk_UA",
	"vi_VN", "zh_CN", "zh_TW",
}

var (
	// urlRe is containsUrl, which NotContainsUrl rejects in names.
	urlRe = regexp.MustCompile(`(www\.|file:|http:|https:)[^\s]+[\w]`)

	booleanPreferences = []string{
		"rememberLastPath", "useCursorPointer", "codeBlockLineNumbers",
		"seamlessEdit", "fullWidthDocuments", "sortCommentsByOrderInDocument",
		"commentsInGutter", "enableSmartText", "showDocumentStats",
	}
	notificationBadges = []string{"disabled", "count", "indicator"}
	sidebarSections    = []string{"starred", "shared", "collections", "personal"}
)

const (
	// maxNameLength and maxAvatarURLLength are the User model's limits
	// (UserValidation.maxNameLength).
	maxNameLength      = 255
	maxAvatarURLLength = 4096

	// flagAvatarUpdated is UserFlag.AvatarUpdated: the user chose their
	// avatar, so sign-ins stop syncing it from the identity provider.
	flagAvatarUpdated = "avatarUpdated"
)

// profile is the body of users.update.
type profile struct {
	name, language, timezone string
	avatarSet                bool
	avatarURL                string
	preferences              map[string]any
}

// readProfile validates the body of users.update (UsersUpdateSchema).
func readProfile(b api.Body) (profile, error) {
	var p profile
	var err error
	if p.name, err = b.String("name"); err != nil {
		return p, err
	}
	if p.avatarSet = b.Has("avatarUrl"); p.avatarSet {
		if p.avatarURL, err = b.String("avatarUrl"); err != nil {
			return p, err
		}
	}
	if p.language, _, err = b.OneOf("language", locales...); err != nil {
		return p, err
	}
	if p.timezone, err = b.String("timezone"); err != nil {
		return p, err
	}
	if b.Has("timezone") && !validTimezone(p.timezone) {
		return p, api.ValidationError("timezone: invalid timezone")
	}
	if b.Set("preferences") {
		if p.preferences, err = readPreferences(b["preferences"]); err != nil {
			return p, err
		}
	}
	return p, nil
}

// validTimezone is zodTimezone: an IANA time zone name.
func validTimezone(tz string) bool {
	if tz == "" || strings.EqualFold(tz, "local") {
		return false
	}
	_, err := time.LoadLocation(tz)
	return err == nil
}

// readPreferences checks preferences against the strict, partial schema of
// UsersUpdateSchema: known keys only, each of its type.
func readPreferences(raw json.RawMessage) (map[string]any, error) {
	var prefs map[string]json.RawMessage
	if err := json.Unmarshal(raw, &prefs); err != nil {
		return nil, api.ValidationError("preferences: invalid value")
	}
	out := make(map[string]any, len(prefs))
	for key, value := range prefs {
		invalid := api.ValidationError("preferences.%s: invalid value", key)
		switch {
		case slices.Contains(booleanPreferences, key):
			var v bool
			if json.Unmarshal(value, &v) != nil {
				return nil, invalid
			}
			out[key] = v
		case key == "notificationBadge":
			var v string
			if json.Unmarshal(value, &v) != nil || !slices.Contains(notificationBadges, v) {
				return nil, invalid
			}
			out[key] = v
		case key == "sidebarSectionOrder":
			var v []string
			if json.Unmarshal(value, &v) != nil || v == nil {
				return nil, invalid
			}
			for _, s := range v {
				if !slices.Contains(sidebarSections, s) {
					return nil, invalid
				}
			}
			out[key] = v
		default:
			return nil, api.ValidationError("preferences: Unrecognized key: %q", key)
		}
	}
	return out, nil
}

// apply sets the profile on u as users.update does: empty names, languages
// and timezones are ignored, and preferences are merged.
func (p profile) apply(u *core.Record) error {
	if p.name != "" {
		if err := validateName(p.name); err != nil {
			return err
		}
		u.Set("name", p.name)
	}
	if p.avatarSet {
		if !validAvatarURL(p.avatarURL) {
			return api.ValidationError("avatarUrl: Must be a URL or relative path")
		}
		u.Set("avatarUrl", p.avatarURL)
		setFlag(u, flagAvatarUpdated, p.avatarURL != "")
	}
	if p.language != "" {
		u.Set("language", p.language)
	}
	if p.timezone != "" {
		u.Set("timezone", p.timezone)
	}
	if p.preferences != nil {
		merged := map[string]any{}
		_ = u.UnmarshalJSONField("preferences", &merged)
		if merged == nil {
			merged = map[string]any{}
		}
		for k, v := range p.preferences {
			merged[k] = v
		}
		u.Set("preferences", merged)
	}
	return nil
}

// validateName is the User model's validation of name.
func validateName(name string) error {
	if n := utf8.RuneCountInString(name); n < 1 || n > maxNameLength {
		return api.ValidationError("User name must be between 1 and %d characters", maxNameLength)
	}
	if urlRe.MatchString(name) {
		return api.ValidationError("name: Must not contain a URL")
	}
	return nil
}

// validAvatarURL is IsUrlOrRelativePath with the length limit: empty, a
// path, or an http(s) URL.
func validAvatarURL(s string) bool {
	if s == "" {
		return true
	}
	if len(s) > maxAvatarURLLength || strings.ContainsAny(s, " \t\n") {
		return false
	}
	u, err := url.Parse(s)
	if err != nil {
		return false
	}
	switch u.Scheme {
	case "":
		return true
	case "http", "https", "ftp":
		return u.Host != ""
	}
	return false
}

// flags reads a user's flags (UserFlag counters).
func flags(u *core.Record) map[string]int {
	out := map[string]int{}
	_ = u.UnmarshalJSONField("flags", &out)
	if out == nil {
		out = map[string]int{}
	}
	return out
}

// setFlag is User.setFlag: the flag set to 1 or 0.
func setFlag(u *core.Record, flag string, value bool) {
	f := flags(u)
	v := 0
	if value {
		v = 1
	}
	if current, ok := f[flag]; ok && current == v {
		return
	}
	f[flag] = v
	u.Set("flags", f)
}
