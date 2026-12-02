package mail

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

// translations translates email strings from the web app's locale files
// (shared/i18n/locales/<CLDR>/translation.json), as server/utils/i18n.ts
// sets up i18next: the keys are the English strings, a missing string falls
// back to the default language and then to the key itself, and values are
// interpolated without escaping.
type translations struct {
	dir string

	mu    sync.Mutex
	files map[string]map[string]string
}

func newTranslations(dir string) *translations {
	return &translations{dir: dir, files: map[string]map[string]string{}}
}

// load returns the strings of a CLDR locale such as "pt_BR", or nil when
// there are none. Each file is read once.
func (tr *translations) load(locale string) map[string]string {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if strs, ok := tr.files[locale]; ok {
		return strs
	}
	var strs map[string]string
	if tr.dir != "" && !strings.ContainsAny(locale, `/\.`) {
		if data, err := os.ReadFile(filepath.Join(tr.dir, locale, "translation.json")); err == nil {
			_ = json.Unmarshal(data, &strs)
		}
	}
	tr.files[locale] = strs
	return strs
}

// T translates key for a CLDR locale, falling back to fallback's strings.
// vars are name, value pairs for its {{ name }} placeholders. A "count"
// var picks the key_plural string when it is not 1 (i18next's v3 JSON
// format; languages with more than two plural forms get the same two).
func (tr *translations) T(locale, fallback, key string, vars ...any) string {
	values := make(map[string]string, len(vars)/2)
	plural := false
	for i := 0; i+1 < len(vars); i += 2 {
		name := fmt.Sprint(vars[i])
		values[name] = fmt.Sprint(vars[i+1])
		if name == "count" {
			plural = values[name] != "1"
		}
	}
	return interpolate(tr.lookup(locale, fallback, key, plural), values)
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

// interpolate fills {{ name }} placeholders. One without a value is left as
// it is, as i18next does.
func interpolate(s string, values map[string]string) string {
	if !strings.Contains(s, "{{") {
		return s
	}
	return placeholder.ReplaceAllStringFunc(s, func(m string) string {
		if v, ok := values[placeholder.FindStringSubmatch(m)[1]]; ok {
			return v
		}
		return m
	})
}

// findLocalesDir finds shared/i18n/locales from the working directory or
// its parent (the repository root, or its pocketbase directory). It returns
// "" when there is none, and emails are then in English.
func findLocalesDir() string {
	for _, dir := range []string{"shared/i18n/locales", "../shared/i18n/locales"} {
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

// bcp47ToCLDR is unicodeBCP47toCLDR in shared/utils/date.ts.
func bcp47ToCLDR(locale string) string {
	return strings.Replace(strings.Replace(locale, "-", "_", 1), "und", "root", 1)
}

var rtlLanguages = map[string]bool{"ar": true, "fa": true, "he": true, "ps": true, "ur": true, "yi": true}

// isRTL is isRTLLanguage in shared/utils/rtl.ts.
func isRTL(locale string) bool {
	code, _, _ := strings.Cut(strings.ToLower(locale), "-")
	code, _, _ = strings.Cut(code, "_")
	return rtlLanguages[code]
}
