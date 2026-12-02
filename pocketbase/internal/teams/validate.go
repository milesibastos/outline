package teams

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
)

// TeamValidation in shared/validations.ts.
const (
	maxNameLength        = 255
	maxDescriptionLength = 1000
	minSubdomainLength   = 2
	maxSubdomainLength   = 32
	maxSelfHostedLength  = 255
	maxDomainLength      = 255
	maxGuidanceMCPLength = 10000
	maxAvatarURLLength   = 4096
	maxCustomThemeLength = 7
)

var defaultShareExpiryDays = []float64{0, 7, 30, 60, 90}

var userRoles = []string{"admin", "member", "viewer", "guest"}

// preferenceKinds are the values each preference takes in
// TeamsUpdateSchema: "bool", a list of allowed strings, or a kind of its own.
var preferenceKinds = map[string]any{
	"seamlessEdit":             "bool",
	"publicBranding":           "bool",
	"viewersCanExport":         "bool",
	"membersCanInvite":         "bool",
	"membersCanCreateApiKey":   "bool",
	"membersCanDeleteAccount":  "bool",
	"previewsInEmails":         "bool",
	"commenting":               []string{"none", "members", "everyone"},
	"customTheme":              "customTheme",
	"tocPosition":              []string{"left", "right"},
	"emailDisplay":             []string{"none", "members", "everyone"},
	"preventDocumentEmbedding": "bool",
	"mcp":                      "bool",
	"disabledEmbeds":           "strings",
	"personalDocs":             "bool",
	"defaultShareExpiryDays":   "shareExpiry",
}

// colorHex is validateColorHex.
var colorHex = regexp.MustCompile(`(?i)^#(?:[0-9A-F]{3,4}|[0-9A-F]{6}|[0-9A-F]{8})$`)

// validateUpdate checks the body against TeamsUpdateSchema.
func validateUpdate(b api.Body) error {
	if b.Has("name") {
		if _, ok, err := api.Get[string](b, "name"); err != nil || !ok {
			return api.ValidationError("name: Invalid input: expected string")
		}
	}
	for _, key := range []string{"description", "avatarUrl", "guidanceMCP", "subdomain"} {
		if _, err := b.String(key); err != nil {
			return err
		}
	}
	if v, _ := b.String("guidanceMCP"); utf8.RuneCountInString(v) > maxGuidanceMCPLength {
		return api.ValidationError("guidanceMCP: Too big: expected string to have <=%d characters", maxGuidanceMCPLength)
	}
	for _, key := range booleans {
		if b.Has(key) {
			if _, ok, err := api.Get[bool](b, key); err != nil || !ok {
				return api.ValidationError("%s: Invalid input: expected boolean", key)
			}
		}
	}
	if _, err := b.OptionalUUID("defaultCollectionId"); err != nil {
		return err
	}
	if b.Has("defaultUserRole") {
		if _, ok, err := b.OneOf("defaultUserRole", userRoles...); err != nil || !ok {
			return api.ValidationError("defaultUserRole: must be one of %s", strings.Join(userRoles, ", "))
		}
	}
	if b.Has("allowedDomains") && !isStringArray(b["allowedDomains"]) {
		return api.ValidationError("allowedDomains: Invalid input: expected array of strings")
	}
	if b.Has("preferences") {
		return validatePreferences(b["preferences"])
	}
	return nil
}

// validatePreferences checks preferences, a strict object of known
// preferences with values of their kind.
func validatePreferences(raw json.RawMessage) error {
	var prefs map[string]json.RawMessage
	if err := json.Unmarshal(raw, &prefs); err != nil || prefs == nil {
		return api.ValidationError("preferences: Invalid input: expected object")
	}
	for key, value := range prefs {
		kind, ok := preferenceKinds[key]
		if !ok {
			return api.ValidationError("preferences: Unrecognized key: %q", key)
		}
		if err := validatePreference(kind, value); err != nil {
			return api.ValidationError("preferences.%s: %s", key, err)
		}
	}
	return nil
}

func validatePreference(kind any, raw json.RawMessage) error {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return err
	}
	switch kind := kind.(type) {
	case []string:
		if s, ok := v.(string); !ok || !slices.Contains(kind, s) {
			return fmt.Errorf("must be one of %s", strings.Join(kind, ", "))
		}
	case string:
		switch kind {
		case "bool":
			if _, ok := v.(bool); !ok {
				return fmt.Errorf("Invalid input: expected boolean")
			}
		case "strings":
			if !isStringArray(raw) {
				return fmt.Errorf("Invalid input: expected array of strings")
			}
		case "shareExpiry":
			if n, ok := v.(float64); !ok || !slices.Contains(defaultShareExpiryDays, n) {
				return errors.New("must be one of the available expiry periods")
			}
		case "customTheme":
			theme, ok := v.(map[string]any)
			if !ok {
				return fmt.Errorf("Invalid input: expected object")
			}
			for key, color := range theme {
				if key != "accent" && key != "accentText" {
					return fmt.Errorf("Unrecognized key: %q", key)
				}
				s, ok := color.(string)
				if !ok || len(s) > maxCustomThemeLength || !colorHex.MatchString(s) {
					return fmt.Errorf("%s: Invalid color", key)
				}
			}
		}
	}
	return nil
}

// isStringArray reports whether raw is a JSON array of strings, as
// z.array(z.string()) takes it: null items are refused.
func isStringArray(raw json.RawMessage) bool {
	var list []any
	if err := json.Unmarshal(raw, &list); err != nil || list == nil {
		return false
	}
	for _, item := range list {
		if _, ok := item.(string); !ok {
			return false
		}
	}
	return true
}

// urlLike is containsUrl in shared/utils/urls.ts.
var urlLike = regexp.MustCompile(`(www\.|file:|http:|https:)[^\s]+\w`)

// subdomainChars is the Team.subdomain pattern.
var subdomainChars = regexp.MustCompile(`(?i)^[a-z\d-]+$`)

// validateTeam runs the Team model's validators on the fields teams.update
// and teamCreator set. As Sequelize validates only the changed attributes
// of a saved model, a stored value that newer rules refuse does not block
// changes to the other settings.
func (h *handlers) validateTeam(team *core.Record) error {
	changed := func(key string) bool {
		return team.IsNew() || team.GetString(key) != team.Original().GetString(key)
	}
	if name := team.GetString("name"); changed("name") {
		if n := utf8.RuneCountInString(name); n < 1 || n > maxNameLength {
			return api.ValidationError("Team name must be between 1 and %d characters", maxNameLength)
		}
		if urlLike.MatchString(name) {
			return api.ValidationError("Must not contain a URL")
		}
	}
	if changed("description") && utf8.RuneCountInString(team.GetString("description")) > maxDescriptionLength {
		return api.ValidationError("Team description must be %d characters or less", maxDescriptionLength)
	}
	if avatar := team.GetString("avatarUrl"); avatar != "" && changed("avatarUrl") {
		if len(avatar) > maxAvatarURLLength {
			return api.ValidationError("avatarUrl must be %d characters or less", maxAvatarURLLength)
		}
		if !isURLOrRelativePath(avatar) {
			return api.ValidationError("Must be a URL or relative path")
		}
	}
	if subdomain := team.GetString("subdomain"); subdomain != "" && changed("subdomain") {
		maxLength := maxSelfHostedLength
		if h.cfg.CloudHosted {
			maxLength = maxSubdomainLength
		}
		switch {
		case subdomain != strings.ToLower(subdomain):
			return api.ValidationError("Validation isLowercase on subdomain failed")
		case len(subdomain) < minSubdomainLength || len(subdomain) > maxLength:
			return api.ValidationError("subdomain must be between %d and %d characters", minSubdomainLength, maxLength)
		case !subdomainChars.MatchString(subdomain):
			return api.ValidationError("Must be only alphanumeric and dashes")
		case auth.ReservedSubdomain(subdomain):
			return api.ValidationError("You chose a restricted word, please try another.")
		}
	}
	if role := team.GetString("defaultUserRole"); changed("defaultUserRole") && role != "viewer" && role != "member" {
		return api.ValidationError("Validation isIn on defaultUserRole failed")
	}
	return nil
}

// isURLOrRelativePath is the IsUrlOrRelativePath validator: an http(s) or
// ftp URL, or a path without a scheme.
func isURLOrRelativePath(s string) bool {
	if strings.ContainsAny(s, " \t\n") {
		return false
	}
	u, err := url.Parse(s)
	if err != nil {
		return false
	}
	return u.Scheme == "" || u.Scheme == "http" || u.Scheme == "https" || u.Scheme == "ftp"
}

// fqdnLabel is a label of a domain name, as validator's isFQDN allows it.
var (
	fqdnLabel = regexp.MustCompile(`^[a-z0-9\x{00a1}-\x{ffff}-]+$`)
	fqdnTLD   = regexp.MustCompile(`^([a-z\x{00a1}-\x{ffff}]{2,}|xn--[a-z0-9-]{2,})$`)
)

// validateDomain runs TeamDomain's validators on a cleaned up name.
func validateDomain(name string) error {
	if len(name) > maxDomainLength {
		return api.ValidationError("name must be %d characters or less", maxDomainLength)
	}
	if !isFQDN(name) {
		return api.ValidationError("Must be a fully qualified domain name")
	}
	return nil
}

// fullWidth are the full-width characters isFQDN refuses in a label.
var fullWidth = regexp.MustCompile(`[\x{ff01}-\x{ff5e}]`)

// isFQDN is validator's isFQDN with its default options: at least two
// labels, no trailing dot, a top-level domain of letters (or punycode), and
// labels of letters, digits and inner dashes, at most 63 characters each.
func isFQDN(name string) bool {
	if len(name) > 253 {
		return false
	}
	labels := strings.Split(name, ".")
	if len(labels) < 2 || !fqdnTLD.MatchString(labels[len(labels)-1]) {
		return false
	}
	for _, label := range labels {
		if len(label) == 0 || len(label) > 63 || !fqdnLabel.MatchString(label) || fullWidth.MatchString(label) ||
			strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return false
		}
	}
	return true
}
