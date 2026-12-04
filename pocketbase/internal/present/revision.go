package present

import (
	"context"
	"strings"
	"unicode/utf8"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
	"github.com/milesibastos/outline/pocketbase/records"
)

// Revisions is presentRevision for each revision. includeContent adds the
// revision's ProseMirror data and its Markdown, titled as
// DocumentHelper.toMarkdown titles a revision; lists leave them out, as
// they can be large.
func (p *Presenter) Revisions(ctx context.Context, revs []*core.Record, includeContent bool) ([]map[string]any, error) {
	var userIDs []string
	for _, r := range revs {
		userIDs = append(append(userIDs, r.GetString("userId")), r.GetStringSlice("collaboratorIds")...)
	}

	// Like the Node presenter, deleted users are included.
	users, err := ByID(p.App, "users", userIDs)
	if err != nil {
		return nil, err
	}

	out := make([]map[string]any, len(revs))
	for i, r := range revs {
		emoji, title := splitTitleEmoji(r.GetString("title"))
		res := map[string]any{
			"id":            r.Id,
			"documentId":    r.GetString("documentId"),
			"title":         title,
			"name":          Nullable(r.GetString("name")),
			"color":         Nullable(r.GetString("color")),
			"collaborators": revisionCollaborators(r, users),
			"createdAt":     Time(r.GetDateTime("createdAt")),
			"createdBy":     User(users[r.GetString("userId")]),
			"createdById":   r.GetString("userId"),
			"deletedAt":     Time(r.GetDateTime("deletedAt")),
		}

		// revision.icon ?? emoji: left out, as undefined, when there is neither.
		if icon := r.GetString("icon"); icon != "" {
			res["icon"] = icon
		} else if emoji != "" {
			res["icon"] = emoji
		}
		var meta map[string]any
		if err := r.UnmarshalJSONField("sourceMetadata", &meta); err == nil && meta != nil {
			source := map[string]any{}
			if authType, ok := meta["authType"]; ok {
				source["authType"] = authType
			}
			res["sourceMetadata"] = source
		}
		if includeContent {
			data, err := content.DocumentData(ctx, p.Content, records.JSON(r, "content"), "", r.GetString("text"))
			if err != nil {
				return nil, err
			}
			text, err := p.Content.ProsemirrorToMarkdown(ctx, data, content.MarkdownOptions{})
			if err != nil {
				return nil, err
			}

			// DocumentHelper.toMarkdown heads a revision with its title even
			// when it is empty, which the converter's title option leaves out.
			res["data"], res["text"] = data, "# "+markdownTitle(r)+"\n\n"+text
		}
		out[i] = res
	}
	return out, nil
}

// revisionCollaborators is Revision.collaborators: the author first, then the
// other collaborators in the order they were recorded.
func revisionCollaborators(r *core.Record, users map[string]*core.Record) []any {
	author := r.GetString("userId")
	out := []any{User(users[author])}
	for _, id := range r.GetStringSlice("collaboratorIds") {
		if u := users[id]; u != nil && id != author {
			out = append(out, User(u))
		}
	}
	return out
}

// markdownTitle is the title DocumentHelper.toMarkdown puts above a
// revision: its emoji icon, if it has one, then its title.
func markdownTitle(r *core.Record) string {
	if icon := r.GetString("icon"); isEmojiIcon(icon) {
		return icon + " " + r.GetString("title")
	}
	return r.GetString("title")
}

// isEmojiIcon is determineIconType(icon) === IconType.Emoji. Outline's own
// icons are named in ASCII letters and custom icons are uuids, so any other
// icon is an emoji.
func isEmojiIcon(icon string) bool {
	if icon == "" {
		return false
	}
	if _, ok := urls.CanonicalUUID(icon); ok {
		return false
	}
	return strings.ContainsFunc(icon, func(r rune) bool { return r >= utf8.RuneSelf })
}

// splitTitleEmoji is parseTitle(title): older revisions stored the emoji
// icon as a prefix of the title. It returns that emoji and the title
// without it.
func splitTitleEmoji(text string) (emoji, title string) {
	title, _, _ = strings.Cut(strings.TrimSpace(text), "\n")
	title = unescapeMarkdown(strings.TrimSpace(strings.TrimPrefix(strings.TrimSuffix(title, "\r"), "#")))
	n := leadingEmojiLen(title)
	if n == 0 {
		return "", title
	}
	return title[:n], strings.TrimSpace(title[n:])
}

// unescapeMarkdown is unescape in shared/utils/markdown.ts.
func unescapeMarkdown(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) && strings.IndexByte(`\*+-.0123456789`, s[i+1]) >= 0 {
			i++
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// leadingEmojiLen is the byte length of the emoji sequence that starts s,
// or 0: a pictographic character, a flag or a keycap, with its variation
// selectors, skin tones and zero-width-joined parts. It stands in for the
// emoji-regex package, closely enough for the titles of old revisions.
func leadingEmojiLen(s string) int {
	n := 0
	for n < len(s) {
		r, size := utf8.DecodeRuneInString(s[n:])
		switch {
		case n == 0 && isRegionalIndicator(r):
			// A flag is a pair of regional indicators.
			if r2, size2 := utf8.DecodeRuneInString(s[size:]); isRegionalIndicator(r2) {
				return size + size2
			}
			return 0
		case n == 0 && strings.ContainsRune("#*0123456789", r):
			// A keycap: the key, an optional variation selector and U+20E3.
			rest := strings.TrimPrefix(s[size:], "️")
			if !strings.HasPrefix(rest, "⃣") {
				return 0
			}
			return len(s) - len(rest) + len("⃣")
		case n == 0 && !isPictographic(r):
			return 0
		case n > 0 && (r == 0xFE0F || r == 0x20E3 || r >= 0x1F3FB && r <= 0x1F3FF || r >= 0xE0020 && r <= 0xE007F):
			// variation selector, keycap, skin tone or tag (subdivision flags)
		case n > 0 && r == 0x200D:
			next, nextSize := utf8.DecodeRuneInString(s[n+size:])
			if !isPictographic(next) {
				return n
			}
			size += nextSize
		case n > 0:
			return n
		}
		n += size
	}
	return n
}

func isRegionalIndicator(r rune) bool { return r >= 0x1F1E6 && r <= 0x1F1FF }

// isPictographic approximates Unicode's Emoji property: the supplementary
// blocks that hold emoji, and below them the code points that are emoji.
// Symbols that share their blocks, such as → ★ ✓ ■, are not.
func isPictographic(r rune) bool {
	if r >= 0x1F000 && r <= 0x1FAFF {
		return true
	}
	for _, span := range bmpEmoji {
		if r < span[0] {
			return false
		}
		if r <= span[1] {
			return true
		}
	}
	return false
}

// bmpEmoji are the code point ranges below U+1F000 with Unicode's Emoji
// property, in order, leaving out # * and the digits, which are emoji only
// as keycaps.
var bmpEmoji = [][2]rune{
	{0xA9, 0xA9}, {0xAE, 0xAE}, {0x203C, 0x203C}, {0x2049, 0x2049}, {0x2122, 0x2122},
	{0x2139, 0x2139}, {0x2194, 0x2199}, {0x21A9, 0x21AA}, {0x231A, 0x231B}, {0x2328, 0x2328},
	{0x23CF, 0x23CF}, {0x23E9, 0x23F3}, {0x23F8, 0x23FA}, {0x24C2, 0x24C2}, {0x25AA, 0x25AB},
	{0x25B6, 0x25B6}, {0x25C0, 0x25C0}, {0x25FB, 0x25FE}, {0x2600, 0x2604}, {0x260E, 0x260E},
	{0x2611, 0x2611}, {0x2614, 0x2615}, {0x2618, 0x2618}, {0x261D, 0x261D}, {0x2620, 0x2620},
	{0x2622, 0x2623}, {0x2626, 0x2626}, {0x262A, 0x262A}, {0x262E, 0x262F}, {0x2638, 0x263A},
	{0x2640, 0x2640}, {0x2642, 0x2642}, {0x2648, 0x2653}, {0x265F, 0x2660}, {0x2663, 0x2663},
	{0x2665, 0x2666}, {0x2668, 0x2668}, {0x267B, 0x267B}, {0x267E, 0x267F}, {0x2692, 0x2697},
	{0x2699, 0x2699}, {0x269B, 0x269C}, {0x26A0, 0x26A1}, {0x26A7, 0x26A7}, {0x26AA, 0x26AB},
	{0x26B0, 0x26B1}, {0x26BD, 0x26BE}, {0x26C4, 0x26C5}, {0x26C8, 0x26C8}, {0x26CE, 0x26CF},
	{0x26D1, 0x26D1}, {0x26D3, 0x26D4}, {0x26E9, 0x26EA}, {0x26F0, 0x26F5}, {0x26F7, 0x26FA},
	{0x26FD, 0x26FD}, {0x2702, 0x2702}, {0x2705, 0x2705}, {0x2708, 0x270D}, {0x270F, 0x270F},
	{0x2712, 0x2712}, {0x2714, 0x2714}, {0x2716, 0x2716}, {0x271D, 0x271D}, {0x2721, 0x2721},
	{0x2728, 0x2728}, {0x2733, 0x2734}, {0x2744, 0x2744}, {0x2747, 0x2747}, {0x274C, 0x274C},
	{0x274E, 0x274E}, {0x2753, 0x2755}, {0x2757, 0x2757}, {0x2763, 0x2764}, {0x2795, 0x2797},
	{0x27A1, 0x27A1}, {0x27B0, 0x27B0}, {0x27BF, 0x27BF}, {0x2934, 0x2935}, {0x2B05, 0x2B07},
	{0x2B1B, 0x2B1C}, {0x2B50, 0x2B50}, {0x2B55, 0x2B55}, {0x3030, 0x3030}, {0x303D, 0x303D},
	{0x3297, 0x3297}, {0x3299, 0x3299},
}
