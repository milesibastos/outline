package documents_test

import (
	"net/http"
	"strings"
	"testing"
)

// maxTextLength is DocumentValidation.maxLength.
const maxTextLength = 1500 * 1024

const textTooLong = "Document text content must be 1536000 characters or less (text)"

// These check the Document model's length validator on text, which runs on
// the text saved rather than the text sent.

func TestCreateValidatesSavedTextLength(t *testing.T) {
	f := setup(t)
	member := f.as(t, f.member)

	// Every line converted to an embed link more than doubles the text,
	// which fits the request's limit.
	const video = "https://www.youtube.com/watch?v=dQw4w9WgXcQ"
	text := strings.Repeat(video+"\n", maxTextLength/(len(video)+1))
	member.Post("/api/documents.create", map[string]any{"title": "Videos", "text": text, "collectionId": f.open.Id}).
		ExpectError(t, http.StatusBadRequest, textTooLong)

	// The same text in a code block is not converted. Its last line makes
	// room for the fence.
	code := "```\n" + strings.TrimSuffix(text, video+"\n")
	member.Post("/api/documents.create", map[string]any{"title": "Code", "text": code, "collectionId": f.open.Id}).Expect(t, http.StatusOK)
}

func TestUpdateValidatesSavedTextLength(t *testing.T) {
	f := setup(t)
	member := f.as(t, f.member)
	id := member.Post("/api/documents.create", map[string]any{"title": "Doc", "text": strings.Repeat("a", maxTextLength), "collectionId": f.open.Id}).
		Expect(t, http.StatusOK).Data()["id"].(string)

	// The appended text fits the request's limit, the text saved does not.
	member.Post("/api/documents.update", map[string]any{"id": id, "text": "b", "append": true}).ExpectError(t, http.StatusBadRequest, textTooLong)

	// A save that leaves the text alone is not checked, as Sequelize only
	// validates changed attributes.
	d := f.find(t, "documents", id)
	d.Set("text", strings.Repeat("a", maxTextLength+1))
	if err := f.app.SaveNoValidate(d); err != nil {
		t.Fatal(err)
	}
	member.Post("/api/documents.update", map[string]any{"id": id, "title": "Renamed"}).Expect(t, http.StatusOK)
}

func TestImportValidatesSavedTextLength(t *testing.T) {
	f := setup(t)
	id := "5e3f0b8c-2d4a-4f6b-9c1e-7a8b9c0d1e50"
	f.importUpload(t, id, true, []byte(strings.Repeat("a", maxTextLength+1)))
	f.as(t, f.admin).Post("/api/documents.import", map[string]any{"collectionId": f.open.Id, "attachmentId": id}).
		ExpectError(t, http.StatusBadRequest, textTooLong)
}

func TestDuplicateValidatesSavedTextLength(t *testing.T) {
	f := setup(t)
	original := f.doc(t, f.open, f.member, "Original", nil)
	withField(original, "content", paragraphs(strings.Repeat("a", maxTextLength+1)))
	if err := f.app.Save(original); err != nil {
		t.Fatal(err)
	}
	f.as(t, f.member).Post("/api/documents.duplicate", map[string]any{"id": original.Id}).ExpectError(t, http.StatusBadRequest, textTooLong)

	// As in validator.js, the variation selectors of emoji are not counted.
	emoji := f.doc(t, f.open, f.member, "Emoji", nil)
	withField(emoji, "content", paragraphs(strings.Repeat("a", maxTextLength-1)+"\u2764\ufe0f"))
	if err := f.app.Save(emoji); err != nil {
		t.Fatal(err)
	}
	f.as(t, f.member).Post("/api/documents.duplicate", map[string]any{"id": emoji.Id}).Expect(t, http.StatusOK)
}
