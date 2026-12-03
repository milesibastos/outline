package content

import "testing"

func TestValidIcon(t *testing.T) {
	for icon, want := range map[string]bool{
		"beaker":                               true, // an icon name
		"🚀":                                    true,
		"go 🚀":                                 true, // emoji-regex is not anchored
		"#️⃣":                                  true,
		"0e9e2c4a-5a24-4c35-9b5f-2a1d1c1f2e3d": true, // a custom emoji
		"":                                     false,
		":)":                                   false,
		"nonsRence":                            false,
	} {
		if got := ValidIcon(icon); got != want {
			t.Errorf("ValidIcon(%q) = %v, want %v", icon, got, want)
		}
	}
}
