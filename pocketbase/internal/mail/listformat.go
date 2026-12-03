package mail

import "strings"

// listPatterns are CLDR's long conjunction list patterns, which
// Intl.ListFormat uses, for the languages Outline is translated into:
// the separator between two items, between items before the last two,
// and before the last of three or more.
type listPattern struct{ pair, middle, end string }

var listPatterns = map[string]listPattern{
	"en":    {" and ", ", ", ", and "},
	"en-GB": {" and ", ", ", " and "},
	"ca":    {" i ", ", ", " i "},
	"cs":    {" a ", ", ", " a "},
	"da":    {" og ", ", ", " og "},
	"de":    {" und ", ", ", " und "},
	"el":    {" και ", ", ", " και "},
	"es":    {" y ", ", ", " y "},
	"fa":    {" و ", "، ", "، و "},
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
	p, ok := listPatterns[lang]
	if !ok {
		code, _, _ := strings.Cut(lang, "-")
		if p, ok = listPatterns[code]; !ok {
			p = listPatterns["en"]
		}
	}
	switch len(items) {
	case 0:
		return ""
	case 1:
		return items[0]
	case 2:
		return items[0] + p.pair + items[1]
	}
	last := len(items) - 1
	return strings.Join(items[:last], p.middle) + p.end + items[last]
}
