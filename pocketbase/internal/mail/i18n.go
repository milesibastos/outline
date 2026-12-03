package mail

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/milesibastos/outline/pocketbase/internal/env"
)

// translations translates email strings from the web app's locale files
// (shared/i18n/locales/<CLDR>/translation.json), as server/utils/i18n.ts
// sets up i18next: the keys are the English strings, a missing string falls
// back to the default language and then to the key itself, and values are
// interpolated without escaping.
type translations struct {
	dir   string
	files sync.Map // CLDR locale -> func() map[string]string
}

func newTranslations(dir string) *translations {
	return &translations{dir: dir}
}

// load returns the strings of a CLDR locale such as "pt_BR", or nil when
// there are none. Each file is read once, without blocking other locales.
func (tr *translations) load(locale string) map[string]string {
	if loader, ok := tr.files.Load(locale); ok {
		return loader.(func() map[string]string)()
	}
	loader, _ := tr.files.LoadOrStore(locale, sync.OnceValue(func() map[string]string {
		var strs map[string]string
		if tr.dir != "" && !strings.ContainsAny(locale, `/\.`) {
			if data, err := os.ReadFile(filepath.Join(tr.dir, locale, "translation.json")); err == nil {
				_ = json.Unmarshal(data, &strs)
			}
		}
		return strs
	}))
	return loader.(func() map[string]string)()
}

// T translates key for a CLDR locale, falling back to fallback's strings.
// vars are name, value pairs for its {{ name }} placeholders. A "count"
// var picks the key_plural string when it is not 1 (i18next's v3 JSON
// format; languages with more than two plural forms get the same two).
func (tr *translations) T(locale, fallback, key string, vars ...any) string {
	plural := false
	for i := 0; i+1 < len(vars); i += 2 {
		if vars[i] == "count" {
			plural = fmt.Sprint(vars[i+1]) != "1"
		}
	}
	return interpolate(tr.lookup(locale, fallback, key, plural), vars)
}

func (tr *translations) lookup(locale, fallback, key string, plural bool) string {
	for _, l := range []string{locale, fallback} {
		strs := tr.load(l)
		if plural {
			if s := strs[key+"_plural"]; s != "" {
				return s
			}
		}
		if s := strs[key]; s != "" {
			return s
		}
	}
	return key
}

var placeholder = regexp.MustCompile(`\{\{\s*([\w.]+)\s*\}\}`)

// interpolate fills {{ name }} placeholders from vars, name, value pairs.
// One without a value is left as it is, as i18next does.
func interpolate(s string, vars []any) string {
	if len(vars) == 0 || !strings.Contains(s, "{{") {
		return s
	}
	return placeholder.ReplaceAllStringFunc(s, func(m string) string {
		name := strings.TrimSpace(m[2 : len(m)-2])
		for i := 0; i+1 < len(vars); i += 2 {
			if vars[i] == name {
				return fmt.Sprint(vars[i+1])
			}
		}
		return m
	})
}

// findLocalesDir finds the translations where the web app does
// (internal/web): under WEB_ROOT, the build's copy before the sources. When
// WEB_ROOT is unset or has neither, it looks in the working directory or its
// parent (the repository root, or its pocketbase directory). It returns ""
// when there is none, and emails are then in English.
func findLocalesDir() string {
	var dirs []string
	if root := env.Get("WEB_ROOT"); root != "" {
		dirs = append(dirs,
			filepath.Join(root, "build", "shared", "i18n", "locales"),
			filepath.Join(root, "shared", "i18n", "locales"),
		)
	}
	dirs = append(dirs, "shared/i18n/locales", "../shared/i18n/locales")
	for _, dir := range dirs {
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			abs, err := filepath.Abs(dir)
			if err == nil {
				return abs
			}
		}
	}
	return ""
}

// cldrToBCP47 is unicodeCLDRtoBCP47 in shared/utils/date.ts.
func cldrToBCP47(locale string) string {
	return strings.Replace(strings.Replace(locale, "_", "-", 1), "root", "und", 1)
}

var rtlLanguages = map[string]bool{"ar": true, "fa": true, "he": true, "ps": true, "ur": true, "yi": true}

// isRTL is isRTLLanguage in shared/utils/rtl.ts.
func isRTL(locale string) bool {
	code, _, _ := strings.Cut(strings.ToLower(locale), "-")
	code, _, _ = strings.Cut(code, "_")
	return rtlLanguages[code]
}
