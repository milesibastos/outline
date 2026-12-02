package present

import "testing"

// TestSplitTitleEmoji mirrors parseTitle's tests in shared/utils.
func TestSplitTitleEmoji(t *testing.T) {
	for _, tc := range []struct{ in, emoji, title string }{
		{"", "", ""},
		{"Plans", "", "Plans"},
		{"# Plans\nbody", "", "Plans"},
		{"😀 Plans", "😀", "Plans"},
		{"😀Plans", "😀", "Plans"},
		{"Plans 😀", "", "Plans 😀"},
		{"👍🏽 Thumbs", "👍🏽", "Thumbs"},
		{"👨‍👩‍👧 Family", "👨‍👩‍👧", "Family"},
		{"🇧🇷 Brasil", "🇧🇷", "Brasil"},
		{"❤️ Love", "❤️", "Love"},
		{`1\. First`, "", "1. First"},
		{"1️⃣ Step", "1️⃣", "Step"},
		{"Ⓜ️ Metro", "Ⓜ️", "Metro"},
		{"⤴️ Up", "⤴️", "Up"},
		{"⭐ Starred", "⭐", "Starred"},

		// Symbols that are not emoji stay in the title.
		{"→ Next steps", "", "→ Next steps"},
		{"★ Favorites", "", "★ Favorites"},
		{"✓ Done", "", "✓ Done"},
		{"■ Notes", "", "■ Notes"},
		{"⌘ Shortcuts", "", "⌘ Shortcuts"},
		{"10 Tips", "", "10 Tips"},
	} {
		emoji, title := splitTitleEmoji(tc.in)
		if emoji != tc.emoji || title != tc.title {
			t.Errorf("splitTitleEmoji(%q) = %q, %q; want %q, %q", tc.in, emoji, title, tc.emoji, tc.title)
		}
	}
}

func TestIsEmojiIcon(t *testing.T) {
	for icon, want := range map[string]bool{
		"": false, "🎉": true, "academicCap": false, "0b4f1c1e-0000-4000-8000-000000000001": false,
	} {
		if got := isEmojiIcon(icon); got != want {
			t.Errorf("isEmojiIcon(%q) = %v, want %v", icon, got, want)
		}
	}
}
