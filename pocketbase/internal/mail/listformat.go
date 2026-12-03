package mail

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// listPattern is one of CLDR's long conjunction list patterns, which
// Intl.ListFormat uses: the separator between two items, between items
// before the last two, and before the last of three or more.
type listPattern struct{ pair, middle, end string }

// listPatterns are the patterns of the languages Outline is translated
// into.
var listPatterns = map[string]listPattern{
	"en":    {" and ", ", ", ", and "},
	"en-GB": {" and ", ", ", " and "},
	"ca":    {" i ", ", ", " i "},
	"cs":    {" a ", ", ", " a "},
	"da":    {" og ", ", ", " og "},
	"de":    {" und ", ", ", " und "},
	"el":    {" και ", ", ", " και "},
	"es":    {" y ", ", ", " y "},
	"fa":    {" و ", "،‏ ", "، و "},
	"fr":    {" et ", ", ", " et "},
	"he":    {" ו", ", ", " ו"},
	"hu":    {" és ", ", ", " és "},
	"id":    {" dan ", ", ", ", dan "},
	"it":    {" e ", ", ", " e "},
	"ja":    {"、", "、", "、"},
	"ko":    {" 및 ", ", ", " 및 "},
	"nb":    {" og ", ", ", " og "},
	"nl":    {" en ", ", ", " en "},
	"pl":    {" i ", ", ", " i "},
	"pt":    {" e ", ", ", " e "},
	"ro":    {" și ", ", ", " și "},
	"sv":    {" och ", ", ", " och "},
	"th":    {"และ", " ", " และ"},
	"tr":    {" ve ", ", ", " ve "},
	"uk":    {" і ", ", ", " і "},
	"vi":    {" và ", ", ", " và "},
	"zh":    {"和", "、", "和"},
}

// FormatList is BaseEmail.formatList, Intl.ListFormat with the long
// conjunction style: "A, B, and C" in English. Languages without a
// pattern here are joined as in English.
func (c *Context) FormatList(items []string) string {
	lang := cldrToBCP47(c.locale)
	code, _, _ := strings.Cut(lang, "-")
	p, ok := listPatterns[lang]
	if !ok {
		if p, ok = listPatterns[code]; !ok {
			p = listPatterns["en"]
		}
	}
	switch len(items) {
	case 0:
		return ""
	case 1:
		return items[0]
	}
	last := len(items) - 1
	sep := p.end
	if last == 1 {
		sep = p.pair
	}
	return strings.Join(items[:last], p.middle) + beforeLast(code, sep, items[last]) + items[last]
}

// spanishE are the words before which ICU writes the Spanish "y" as "e":
// those that start with an "i" sound, but not "hia" or "hie".
var spanishE = regexp.MustCompile(`(?i)^(?:i|hi$|hi[^ae])`)

// beforeLast is sep before the last item as ICU's ListFormatter adapts it
// to that item: the Spanish "y" is "e" before an "i" sound, and the Hebrew
// "ו" takes a hyphen before an item that does not start in Hebrew.
func beforeLast(code, sep, last string) string {
	switch code {
	case "es":
		if spanishE.MatchString(last) {
			return strings.Replace(sep, "y", "e", 1)
		}
	case "he":
		if r, _ := utf8.DecodeRuneInString(last); last != "" && (r < 0x0590 || r > 0x05FF) {
			return sep + "-"
		}
	}
	return sep
}
