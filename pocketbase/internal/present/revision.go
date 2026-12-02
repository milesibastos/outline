package present

import (
	"context"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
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
		icon := Nullable(r.GetString("icon"))
		if icon == nil && emoji != "" {
			icon = emoji
		}
		res := map[string]any{
			"id":            r.Id,
			"documentId":    r.GetString("documentId"),
			"title":         title,
			"name":          Nullable(r.GetString("name")),
			"icon":          icon,
			"color":         Nullable(r.GetString("color")),
			"collaborators": revisionCollaborators(r, users),
			"createdAt":     Time(r.GetDateTime("createdAt")),
			"createdBy":     User(users[r.GetString("userId")]),
			"createdById":   r.GetString("userId"),
			"deletedAt":     Time(r.GetDateTime("deletedAt")),
		}
		var meta map[string]any
		if err := r.UnmarshalJSONField("sourceMetadata", &meta); err == nil && meta != nil {
			res["sourceMetadata"] = map[string]any{"authType": meta["authType"]}
		}
		if includeContent {
			data, err := content.DocumentData(ctx, p.Content, rawJSON(r, "content"), "", r.GetString("text"))
			if err != nil {
				return nil, err
			}
			text, err := p.Content.ProsemirrorToMarkdown(ctx, data, markdownTitle(r))
			if err != nil {
				return nil, err
			}
			res["data"], res["text"] = data, text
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
	return slices.Clip(out)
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
// or 0: a pictographic character or a flag, with its variation selectors,
// skin tones, keycap and zero-width-joined parts. It stands in for the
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

// isPictographic approximates Unicode's Extended_Pictographic property by
// the blocks that hold emoji.
func isPictographic(r rune) bool {
	switch {
	case r >= 0x1F000 && r <= 0x1FAFF, r >= 0x2600 && r <= 0x27BF, r >= 0x2300 && r <= 0x23FF,
		r >= 0x2B00 && r <= 0x2BFF, r >= 0x2190 && r <= 0x21FF, r >= 0x25A0 && r <= 0x25FF:
		return true
	}
	return slices.Contains([]rune{0xA9, 0xAE, 0x203C, 0x2049, 0x2122, 0x2139, 0x3030, 0x303D, 0x3297, 0x3299}, r)
}
