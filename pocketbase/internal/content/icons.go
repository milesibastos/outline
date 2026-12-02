package content

import "github.com/milesibastos/outline/pocketbase/internal/urls"

// MarkdownTitle is the title DocumentHelper.toMarkdown writes as a heading:
// the title, after the icon when the icon is an emoji.
func MarkdownTitle(title, icon string) string {
	if isEmojiIcon(icon) {
		return icon + " " + title
	}
	return title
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
