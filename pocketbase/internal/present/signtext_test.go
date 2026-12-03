package present_test

import (
	"regexp"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// Ports the attachmentsToSignedUrls cases of
// server/models/helpers/TextHelper.test.ts (Presenter.SignText).
func TestTextHelperAttachmentsToSignedUrls(t *testing.T) {
	app := testutil.App(t)
	p := &present.Presenter{App: app}
	team := testutil.Team(t, app, "Acme")
	user := testutil.User(t, app, team, "user@acme.test", "member")
	other := testutil.Team(t, app, "Other")
	alien := testutil.User(t, app, other, "alien@other.test", "member")
	attachment := func(t *testing.T, teamID, userID string) string {
		t.Helper()
		a := testutil.Save(t, app, "attachments", map[string]any{
			"teamId": teamID, "userId": userID, "key": "uploads/" + userID + "/" + uuid.NewString() + "/image.png",
			"contentType": "image/png", "size": 1, "acl": "private",
		})
		return files.RedirectURL(a.Id)
	}
	sign := func(key string) (string, error) { return "https://signed.test/" + key + "?sig=x", nil }
	signText := func(t *testing.T, text string) string {
		t.Helper()
		out, err := p.SignText(text, team.Id, sign)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}

	t.Run("should return the text when there are no attachments", func(t *testing.T) {
		if text := "<p>No attachments here</p>"; signText(t, text) != text {
			t.Fatal("text changed")
		}
	})
	t.Run("should replace each attachment url with a signed url", func(t *testing.T) {
		first, second := attachment(t, team.Id, user.Id), attachment(t, team.Id, user.Id)
		result := signText(t, `<img src="`+first+`"><img src="`+second+`"><a href="`+first+`">file</a>`)
		var urls []string
		for _, m := range regexp.MustCompile(`(?:src|href)="([^"]+)"`).FindAllStringSubmatch(result, -1) {
			urls = append(urls, m[1])
		}
		if strings.Contains(result, "/api/attachments.redirect") || len(urls) != 3 || urls[0] == urls[1] || urls[2] != urls[0] {
			t.Fatalf("unexpected result %s", result)
		}
	})
	t.Run("should not sign attachments from another team", func(t *testing.T) {
		text := `<img src="` + attachment(t, other.Id, alien.Id) + `">`
		if signText(t, text) != text {
			t.Fatal("signed another team's attachment")
		}
	})
}
