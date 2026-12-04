package emojis_test

import (
	"net/http"
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/emojis"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

type fixture struct {
	app                       core.App
	handler                   http.Handler
	team                      *core.Record
	admin, user, other, guest *core.Record
	outsider                  *core.Record
}

func setup(t *testing.T) *fixture {
	t.Helper()
	app := testutil.App(t)
	deps := service.Deps{}.WithDefaults(app)
	events.Register(app, deps.Events, emojis.Audited...)
	emojis.Register(app, deps, files.Config{SecretKey: "secret", URL: "http://localhost"})
	f := &fixture{app: app, handler: testutil.Handler(t, app), team: testutil.Team(t, app, "Acme")}
	f.admin = testutil.User(t, app, f.team, "admin@acme.test", "admin")
	f.user = testutil.User(t, app, f.team, "user@acme.test", "member")
	f.other = testutil.User(t, app, f.team, "other@acme.test", "member")
	f.guest = testutil.User(t, app, f.team, "guest@acme.test", "guest")
	f.outsider = testutil.User(t, app, testutil.Team(t, app, "Other"), "out@other.test", "member")
	return f
}

func (f *fixture) as(t *testing.T, u *core.Record) *testutil.Client {
	return testutil.NewClient(t, f.app, f.handler, u)
}

// attachment is buildAttachment: a small PNG uploaded by user, in no
// document, with extra columns.
func (f *fixture) attachment(t *testing.T, user *core.Record, extra map[string]any) *core.Record {
	data := map[string]any{
		"teamId": user.GetString("teamId"), "userId": user.Id, "key": "uploads/" + user.Id + "/x/emoji.png",
		"contentType": "image/png", "size": 100, "acl": "private",
	}
	for k, v := range extra {
		data[k] = v
	}
	return testutil.Save(t, f.app, "attachments", data)
}

// emoji is buildEmoji: an emoji by user with its own attachment.
func (f *fixture) emoji(t *testing.T, user *core.Record, name string) *core.Record {
	return testutil.Save(t, f.app, "emojis", map[string]any{
		"name": name, "teamId": user.GetString("teamId"), "createdById": user.Id,
		"attachmentId": f.attachment(t, user, nil).Id,
	})
}

func (f *fixture) exists(t *testing.T, collection, id string) bool {
	return testutil.Count(t, f.app, collection, dbx.HashExp{"id": id}) == 1
}

func TestEmojisCreate(t *testing.T) {
	f := setup(t)

	// should not allow guests to create an emoji
	f.as(t, f.guest).Post("/api/emojis.create", map[string]any{"name": "party", "attachmentId": f.attachment(t, f.guest, nil).Id}).Expect(t, http.StatusForbidden)

	// should create an emoji
	attachment := f.attachment(t, f.user, nil)
	res := f.as(t, f.user).Post("/api/emojis.create", map[string]any{"name": "party", "attachmentId": attachment.Id}).Expect(t, http.StatusOK)
	data := res.Data()
	if data["name"] != "party" || data["url"] != "/api/attachments.redirect?id="+attachment.Id ||
		data["createdById"] != f.user.Id || data["createdBy"].(map[string]any)["id"] != f.user.Id {
		t.Fatalf("unexpected emoji %v", data)
	}
	if p := res.JSON["policies"].([]any)[0].(map[string]any)["abilities"].(map[string]any); p["update"] != true || p["delete"] != true {
		t.Fatalf("unexpected policy %v", p)
	}
	if testutil.Count(t, f.app, "events", dbx.HashExp{"name": "emojis.create", "modelId": data["id"]}) != 1 {
		t.Fatal("expected an emojis.create event")
	}

	// Names are unique in the workspace, and so are images.
	f.as(t, f.other).Post("/api/emojis.create", map[string]any{"name": "party", "attachmentId": f.attachment(t, f.other, nil).Id}).
		ExpectError(t, http.StatusBadRequest, `Emoji with name "party" already exists.`)
	f.as(t, f.user).Post("/api/emojis.create", map[string]any{"name": "again", "attachmentId": attachment.Id}).
		ExpectError(t, http.StatusBadRequest, "Attachment is already used by another emoji")
	f.as(t, f.user).Post("/api/emojis.create", map[string]any{"name": "Party!", "attachmentId": f.attachment(t, f.user, nil).Id}).
		ExpectError(t, http.StatusBadRequest, "emoji name can only contain lowercase letters, numbers, and underscores")
	f.as(t, f.user).Post("/api/emojis.create", map[string]any{"name": strings.Repeat("a", 26), "attachmentId": attachment.Id}).Expect(t, http.StatusBadRequest)

	// Another user's attachment cannot be read by a member.
	f.as(t, f.other).Post("/api/emojis.create", map[string]any{"name": "mine", "attachmentId": f.attachment(t, f.user, nil).Id}).Expect(t, http.StatusForbidden)
	f.as(t, f.user).Post("/api/emojis.create", map[string]any{"name": "gone", "attachmentId": "550e8400-e29b-41d4-a716-446655440000"}).Expect(t, http.StatusNotFound)
}

func TestEmojisCreateRejectsAttachments(t *testing.T) {
	f := setup(t)
	doc := testutil.Document(t, f.app, testutil.Collection(t, f.app, f.user, "Open", "read_write"), f.user, "Doc", nil)
	for name, tc := range map[string]struct {
		extra   map[string]any
		message string
	}{
		"a document":   {map[string]any{"documentId": doc.Id}, "Attachment cannot be used as an emoji"},
		"an SVG":       {map[string]any{"contentType": "image/svg+xml"}, "Emoji must be a PNG, WebP, GIF, or JPEG image"},
		"an oversized": {map[string]any{"size": 100_000_000}, "Emoji is too large – the maximum size is 976.56 KB"},
	} {
		// should not allow using <kind> attachment
		f.as(t, f.user).Post("/api/emojis.create", map[string]any{"name": "party", "attachmentId": f.attachment(t, f.user, tc.extra).Id}).
			ExpectError(t, http.StatusBadRequest, tc.message)
		if testutil.Count(t, f.app, "emojis") != 0 {
			t.Fatalf("expected no emoji from %s attachment", name)
		}
	}
}

func TestEmojisUpdate(t *testing.T) {
	f := setup(t)

	// should require authentication
	testutil.Anonymous(t, f.handler).Post("/api/emojis.update", map[string]any{
		"id": "00000000-0000-0000-0000-000000000000", "attachmentId": "00000000-0000-0000-0000-000000000000",
	}).Expect(t, http.StatusUnauthorized)

	// should replace the emoji attachment
	emoji := f.emoji(t, f.user, "party")
	old := emoji.GetString("attachmentId")
	next := f.attachment(t, f.user, nil)
	data := f.as(t, f.user).Post("/api/emojis.update", map[string]any{"id": emoji.Id, "attachmentId": next.Id}).Expect(t, http.StatusOK).Data()
	if data["id"] != emoji.Id || data["name"] != "party" {
		t.Fatalf("unexpected emoji %v", data)
	}
	updated, _ := f.app.FindRecordById("emojis", emoji.Id)
	if updated.GetString("attachmentId") != next.Id || f.exists(t, "attachments", old) {
		t.Fatal("expected the new attachment and the old one deleted")
	}

	// should allow a team admin to replace another user's emoji
	f.as(t, f.admin).Post("/api/emojis.update", map[string]any{"id": emoji.Id, "attachmentId": f.attachment(t, f.admin, nil).Id}).Expect(t, http.StatusOK)
	if updated, _ = f.app.FindRecordById("emojis", emoji.Id); updated.GetString("createdById") != f.admin.Id {
		t.Fatal("expected the admin as the emoji's creator")
	}

	// should not allow a non-owner to replace another user's emoji, nor one
	// from another team
	f.as(t, f.other).Post("/api/emojis.update", map[string]any{"id": emoji.Id, "attachmentId": f.attachment(t, f.other, nil).Id}).Expect(t, http.StatusForbidden)
	f.as(t, f.outsider).Post("/api/emojis.update", map[string]any{"id": emoji.Id, "attachmentId": f.attachment(t, f.outsider, nil).Id}).Expect(t, http.StatusForbidden)

	// should return 404 for non-existent emoji and attachment. The attachment
	// exists, so the 404 is the emoji's: next went with the admin's update.
	f.as(t, f.user).Post("/api/emojis.update", map[string]any{"id": "550e8400-e29b-41d4-a716-446655440000", "attachmentId": f.attachment(t, f.user, nil).Id}).
		ExpectError(t, http.StatusNotFound, "Resource not found")
	mine := f.emoji(t, f.user, "mine")
	f.as(t, f.user).Post("/api/emojis.update", map[string]any{"id": mine.Id, "attachmentId": "550e8400-e29b-41d4-a716-446655440000"}).Expect(t, http.StatusNotFound)

	// The emoji is authorized before the attachment is checked, as in Node.
	f.as(t, f.other).Post("/api/emojis.update", map[string]any{"id": mine.Id, "attachmentId": "550e8400-e29b-41d4-a716-446655440000"}).Expect(t, http.StatusForbidden)

	// should not allow using a document attachment, nor another emoji's
	doc := testutil.Document(t, f.app, testutil.Collection(t, f.app, f.user, "Open", "read_write"), f.user, "Doc", nil)
	f.as(t, f.user).Post("/api/emojis.update", map[string]any{"id": mine.Id, "attachmentId": f.attachment(t, f.user, map[string]any{"documentId": doc.Id}).Id}).Expect(t, http.StatusBadRequest)
	other := f.emoji(t, f.user, "other")
	f.as(t, f.user).Post("/api/emojis.update", map[string]any{"id": mine.Id, "attachmentId": other.GetString("attachmentId")}).
		ExpectError(t, http.StatusBadRequest, "Attachment is already used by another emoji")
	if !f.exists(t, "emojis", other.Id) || !f.exists(t, "attachments", mine.GetString("attachmentId")) {
		t.Fatal("expected both emojis and their attachments kept")
	}

	// A writer that renames an emoji gets the model's name validations.
	mine.Set("name", "Mine!")
	if err := f.app.Save(mine); err == nil || !strings.Contains(err.Error(), "can only contain lowercase letters") {
		t.Fatalf("expected the name refused, got %v", err)
	}
	mine.Set("name", "other")
	if err := f.app.Save(mine); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("expected the taken name refused, got %v", err)
	}
	mine.Set("name", "mine")
	if err := f.app.Save(mine); err != nil {
		t.Fatalf("expected an unchanged name kept, got %v", err)
	}
}

func TestEmojisDelete(t *testing.T) {
	f := setup(t)
	emoji := f.emoji(t, f.user, "party")
	f.as(t, f.other).Post("/api/emojis.delete", map[string]any{"id": emoji.Id}).Expect(t, http.StatusForbidden)

	// should delete the emoji and its attachment
	f.as(t, f.user).Post("/api/emojis.delete", map[string]any{"id": emoji.Id}).Expect(t, http.StatusOK)
	if f.exists(t, "emojis", emoji.Id) || f.exists(t, "attachments", emoji.GetString("attachmentId")) {
		t.Fatal("expected the emoji and its attachment deleted")
	}
	if testutil.Count(t, f.app, "events", dbx.HashExp{"name": "emojis.delete", "modelId": emoji.Id}) != 1 {
		t.Fatal("expected an emojis.delete event")
	}
	f.as(t, f.user).Post("/api/emojis.delete", map[string]any{"id": emoji.Id}).Expect(t, http.StatusNotFound)
}

func TestEmojisInfoAndList(t *testing.T) {
	f := setup(t)
	party := f.emoji(t, f.user, "party")
	f.emoji(t, f.admin, "party_parrot")
	f.emoji(t, f.admin, "wave")
	f.emoji(t, f.outsider, "party")
	user := f.as(t, f.user)

	user.Post("/api/emojis.info", nil).ExpectError(t, http.StatusBadRequest, "body: Either id or name is required")
	for _, body := range []map[string]any{{"id": party.Id}, {"name": "party"}} {
		res := user.Post("/api/emojis.info", body).Expect(t, http.StatusOK)
		if res.Data()["id"] != party.Id {
			t.Fatalf("unexpected emoji for %v: %v", body, res.Data())
		}
	}
	f.as(t, f.outsider).Post("/api/emojis.info", map[string]any{"id": party.Id}).Expect(t, http.StatusForbidden)
	user.Post("/api/emojis.info", map[string]any{"name": "nope"}).Expect(t, http.StatusNotFound)

	res := user.Post("/api/emojis.list", map[string]any{"query": "PARTY"}).Expect(t, http.StatusOK)
	if got := res.List(); len(got) != 2 || res.JSON["pagination"].(map[string]any)["total"] != float64(2) || len(res.JSON["policies"].([]any)) != 2 {
		t.Fatalf("unexpected search %v", res.JSON)
	}
	if got := user.Post("/api/emojis.list", map[string]any{"query": "_"}).Expect(t, http.StatusOK).List(); len(got) != 1 || got[0]["name"] != "party_parrot" {
		t.Fatalf("expected _ matched literally, got %v", got)
	}
	if got := user.Post("/api/emojis.list", nil).Expect(t, http.StatusOK).List(); len(got) != 3 {
		t.Fatalf("expected the workspace's 3 emojis, got %v", got)
	}
}

func TestEmojisRedirect(t *testing.T) {
	f := setup(t)
	emoji := f.emoji(t, f.user, "party")
	anon := testutil.Anonymous(t, f.handler)
	redirect := func(c *testutil.Client, query string, status int) {
		t.Helper()
		c.Get("/api/emojis.redirect?"+query).Expect(t, status)
	}

	// The workspace gets a signed URL, cached as long as it lasts.
	res := f.as(t, f.other).Get("/api/emojis.redirect?id="+emoji.Id).Expect(t, http.StatusFound)
	if !strings.HasPrefix(res.Header().Get("Location"), "http://localhost/api/files.get?sig=") ||
		!strings.HasSuffix(res.Header().Get("Cache-Control"), ", immutable") {
		t.Fatalf("unexpected redirect %v", res.Header())
	}
	redirect(f.as(t, f.outsider), "id="+emoji.Id, http.StatusForbidden)
	redirect(anon, "id="+emoji.Id, http.StatusForbidden)
	redirect(anon, "id=nope", http.StatusBadRequest)

	// A published share of the same workspace lets anyone load it. Self
	// hosted, a share's urlId is looked up in the newest workspace.
	team := testutil.Team(t, f.app, "Newest")
	owner := testutil.User(t, f.app, team, "owner@newest.test", "admin")
	emoji = f.emoji(t, owner, "party")
	c := testutil.Collection(t, f.app, owner, "Open", "read_write")
	testutil.Set(t, f.app, c, "sharing", true)
	doc := testutil.Document(t, f.app, c, owner, "Doc", nil)
	share := testutil.Save(t, f.app, "shares", map[string]any{
		"teamId": team.Id, "userId": owner.Id, "documentId": doc.Id, "published": true, "urlId": "team-handbook",
	})
	redirect(anon, "id="+emoji.Id+"&shareId="+share.Id, http.StatusFound)
	redirect(anon, "id="+emoji.Id+"&shareId=team-handbook", http.StatusFound)
	redirect(anon, "id="+f.emoji(t, f.outsider, "theirs").Id+"&shareId="+share.Id, http.StatusForbidden)
	testutil.Set(t, f.app, share, "revokedAt", types.NowDateTime())
	redirect(anon, "id="+emoji.Id+"&shareId="+share.Id, http.StatusNotFound)
}
