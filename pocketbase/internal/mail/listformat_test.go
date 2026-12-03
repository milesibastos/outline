package mail

import "testing"

func TestFormatList(t *testing.T) {
	items := []string{"Ada", "Bob", "Cy"}
	for _, tc := range []struct {
		locale string
		items  []string
		want   string
	}{
		{"en_US", items, "Ada, Bob, and Cy"},
		{"en_US", items[:2], "Ada and Bob"},
		{"en_US", items[:1], "Ada"},
		{"en_GB", items, "Ada, Bob and Cy"},
		{"pt_BR", items, "Ada, Bob e Cy"},
		{"de_DE", items[:2], "Ada und Bob"},
		{"ja_JP", items, "Ada、Bob、Cy"},
		{"zh_CN", items, "Ada、Bob和Cy"},
		{"xx_XX", items, "Ada, Bob, and Cy"},

		// The conjunctions ICU adapts to the last item.
		{"es_ES", []string{"Ana", "Isabel"}, "Ana e Isabel"},
		{"es_ES", []string{"Ana", "Bob", "Hilda"}, "Ana, Bob e Hilda"},
		{"es_ES", []string{"Ana", "Hielo"}, "Ana y Hielo"},
		{"es_ES", []string{"Isabel", "Bob"}, "Isabel y Bob"},
		{"he_IL", items, "Ada, Bob ו-Cy"},
		{"he_IL", []string{"אבי", "בני"}, "אבי ובני"},
		{"fa_IR", items, "Ada،‏ Bob، و Cy"},
	} {
		c := &Context{locale: tc.locale}
		if got := c.FormatList(tc.items); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.locale, got, tc.want)
		}
	}
}
