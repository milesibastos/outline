package content

import (
	"strings"
	"unicode"

	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

// MarkdownTitle is the title DocumentHelper.toMarkdown writes as a heading:
// the title, after the icon when the icon is an emoji.
func MarkdownTitle(title, icon string) string {
	if isEmojiIcon(icon) {
		return icon + " " + title
	}
	return title
}

// ValidIcon is zodIconType: text with an emoji in it, one of Outline's
// icon names, or a custom emoji's uuid.
func ValidIcon(icon string) bool {
	if _, ok := iconNames[icon]; ok {
		return true
	}
	_, isUUID := urls.CanonicalUUID(icon)
	return isUUID || HasEmoji(icon)
}

// HasEmoji is whether s has an emoji in it, as emoji-regex finds one.
func HasEmoji(s string) bool { return strings.ContainsFunc(s, isEmoji) }

// isEmoji approximates the emoji-regex package the Node server validates
// with: pictographs, symbols and regional indicators shown as emoji, and
// the keycap mark of the keycap emojis (#️⃣, *️⃣, 0️⃣ to 9️⃣).
func isEmoji(r rune) bool {
	switch {
	case r >= 0x1F000 && r <= 0x1FAFF, // pictographs, emoticons, flags
		r >= 0x2600 && r <= 0x27BF, // miscellaneous symbols and dingbats
		r >= 0x2300 && r <= 0x23FF, // technical (watch, hourglass)
		r >= 0x2B00 && r <= 0x2BFF, // arrows, stars, circles
		r == 0x00A9, r == 0x00AE, r == 0x203C, r == 0x2049, r == 0x2122, r == 0x2139,
		r >= 0x2194 && r <= 0x21AA, r == 0x24C2, r >= 0x25AA && r <= 0x25FE,
		r == 0x2934, r == 0x2935, // right arrow curving up and down
		r == 0x20E3, // combining enclosing keycap
		r == 0x3030, r == 0x303D, r == 0x3297, r == 0x3299:
		return unicode.IsPrint(r)
	}
	return false
}

// isEmojiIcon is determineIconType(icon) === IconType.Emoji: an icon that
// is neither one of Outline's icon names nor a custom emoji's id.
func isEmojiIcon(icon string) bool {
	if icon == "" {
		return false
	}
	if _, ok := iconNames[icon]; ok {
		return false
	}
	_, isUUID := urls.CanonicalUUID(icon)
	return !isUUID
}

// iconNames are Outline's icon names (shared/utils/IconNames.ts).
var iconNames = map[string]struct{}{
	"academicCap": {}, "bicycle": {}, "beaker": {}, "buildingBlocks": {},
	"bookmark": {}, "browser": {}, "collection": {}, "coins": {}, "camera": {},
	"carrot": {}, "clock": {}, "cloud": {}, "code": {}, "database": {},
	"done": {}, "email": {}, "eye": {}, "feedback": {}, "flame": {},
	"graph": {}, "globe": {}, "hashtag": {}, "info": {}, "icecream": {},
	"image": {}, "internet": {}, "leaf": {}, "library": {}, "lightbulb": {},
	"lightning": {}, "letter": {}, "math": {}, "moon": {}, "notepad": {},
	"padlock": {}, "palette": {}, "pencil": {}, "plane": {}, "promote": {},
	"ramen": {}, "question": {}, "server": {}, "sun": {}, "shapes": {},
	"sport": {}, "smiley": {}, "target": {}, "team": {}, "terminal": {},
	"thumbsup": {}, "truck": {}, "tools": {}, "vehicle": {}, "warning": {},
	"bag-shopping": {}, "book": {}, "brush": {}, "cake-candles": {}, "cat": {},
	"clapperboard": {}, "compact-disc": {}, "cookie-bite": {}, "crow": {},
	"crown": {}, "cube": {}, "dna": {}, "dog": {}, "dollar-sign": {},
	"display": {}, "droplet": {}, "face-dizzy": {}, "face-grin-stars": {},
	"face-laugh": {}, "face-meh": {}, "face-smile-beam": {},
	"face-smile-wink": {}, "face-surprise": {}, "feather": {}, "fish": {},
	"folder-closed": {}, "flask-vial": {}, "gamepad": {}, "gauge": {},
	"gem": {}, "gift": {}, "hammer": {}, "hands-clapping": {}, "heart": {},
	"industry": {}, "kit-medical": {}, "laptop": {}, "laptop-code": {},
	"magnet": {}, "map": {}, "microchip": {}, "mountain-sun": {}, "mug-hot": {},
	"network-wired": {}, "newspaper": {}, "paint-roller": {}, "passport": {},
	"paw": {}, "pen-ruler": {}, "peso-sign": {}, "phone-volume": {},
	"pizza-slice": {}, "prescription": {}, "puzzle-piece": {}, "rainbow": {},
	"record-vinyl": {}, "road": {}, "robot": {}, "rocket": {}, "sailboat": {},
	"scissors": {}, "seedling": {}, "shield": {}, "shirt": {}, "shop": {},
	"snowflake": {}, "socks": {}, "solar-panel": {}, "spa": {},
	"star-and-crescent": {}, "star-of-life": {}, "sterling-sign": {},
	"swatchbook": {}, "tent": {}, "tooth": {}, "tower-cell": {}, "tractor": {},
	"train": {}, "tree": {}, "trophy": {}, "umbrella": {}, "umbrella-beach": {},
	"universal-access": {}, "user-graduate": {}, "utensils": {}, "vault": {},
	"wand-sparkles": {}, "web-awesome": {}, "wheelchair-move": {}, "worm": {},
	"yen-sign": {}, "apple": {}, "windows": {}, "android": {}, "square-js": {},
	"python": {}, "x-twitter": {}, "bluesky": {}, "github": {}, "gitlab": {},
	"discord": {}, "docker": {}, "codepen": {}, "dropbox": {}, "paypal": {},
	"shopify": {}, "swift": {}, "slack": {}, "circle": {}, "square": {},
	"pentagon": {}, "hexagon": {}, "diamond": {}, "spiral": {},
}
