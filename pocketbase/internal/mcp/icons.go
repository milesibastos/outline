package mcp

import "sync"

// IconNames are iconNames (shared/utils/IconNames.ts): the named icons a
// document or collection may use, served as the outline://icons resource.
// TestIconNames keeps the list in sync with the TypeScript file.
var IconNames = []string{
	"academicCap", "bicycle", "beaker", "buildingBlocks", "bookmark", "browser",
	"collection", "coins", "camera", "carrot", "clock", "cloud", "code",
	"database", "done", "email", "eye", "feedback", "flame", "graph", "globe",
	"hashtag", "info", "icecream", "image", "internet", "leaf", "library",
	"lightbulb", "lightning", "letter", "math", "moon", "notepad", "padlock",
	"palette", "pencil", "plane", "promote", "ramen", "question", "server",
	"sun", "shapes", "sport", "smiley", "target", "team", "terminal",
	"thumbsup", "truck", "tools", "vehicle", "warning", "bag-shopping", "book",
	"brush", "cake-candles", "cat", "clapperboard", "compact-disc",
	"cookie-bite", "crow", "crown", "cube", "dna", "dog", "dollar-sign",
	"display", "droplet", "face-dizzy", "face-grin-stars", "face-laugh",
	"face-meh", "face-smile-beam", "face-smile-wink", "face-surprise",
	"feather", "fish", "folder-closed", "flask-vial", "gamepad", "gauge", "gem",
	"gift", "hammer", "hands-clapping", "heart", "industry", "kit-medical",
	"laptop", "laptop-code", "magnet", "map", "microchip", "mountain-sun",
	"mug-hot", "network-wired", "newspaper", "paint-roller", "passport", "paw",
	"pen-ruler", "peso-sign", "phone-volume", "pizza-slice", "prescription",
	"puzzle-piece", "rainbow", "record-vinyl", "road", "robot", "rocket",
	"sailboat", "scissors", "seedling", "shield", "shirt", "shop", "snowflake",
	"socks", "solar-panel", "spa", "star-and-crescent", "star-of-life",
	"sterling-sign", "swatchbook", "tent", "tooth", "tower-cell", "tractor",
	"train", "tree", "trophy", "umbrella", "umbrella-beach", "universal-access",
	"user-graduate", "utensils", "vault", "wand-sparkles", "web-awesome",
	"wheelchair-move", "worm", "yen-sign", "apple", "windows", "android",
	"square-js", "python", "x-twitter", "bluesky", "github", "gitlab",
	"discord", "docker", "codepen", "dropbox", "paypal", "shopify", "swift",
	"slack", "circle", "square", "pentagon", "hexagon", "diamond", "spiral",
}

// iconNamesResourceURI is the URI of the resource that lists IconNames.
const iconNamesResourceURI = "outline://icons"

// iconsResource serves IconNames as JSON. It is a resource rather than an
// enum in every icon field's schema, so tools/list stays small.
func iconsResource() Resource {
	return Resource{
		URI:         iconNamesResourceURI,
		Name:        "icons",
		Title:       "Icon names",
		Description: "The names of the icons available for document and collection icons.",
		MimeType:    "application/json",
		Read:        func() (ResourceContents, error) { return iconsContents(), nil },
	}
}

// iconsContents is the icons resource, encoded once.
var iconsContents = sync.OnceValue(func() ResourceContents {
	return ResourceContents{URI: iconNamesResourceURI, MimeType: "application/json", Text: stringify(IconNames)}
})
