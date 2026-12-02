package urls

import "testing"

// The tokens must match the Node server's, so links in emails sent by
// either server keep working.
func TestLinkTokens(t *testing.T) {
	const secret, user = "secret", "6f9619ff-8b86-4d11-b42d-00c04fc964ff"

	// Computed with Node's crypto.createHash("sha256").
	if got := UnsubscribeToken(secret, user, "documents.update"); got != "08843d3eafe9816285bd7b6162e6e12ded82d811f2552514450850f5b48b9dc2" {
		t.Fatalf("unexpected token %q", got)
	}
	if got := PixelToken(secret, "n1"); got != "b8c96dbdacef8ea06d3d6ed2b301520469aa6518717e65f6c075e8bad5e56aa3" {
		t.Fatalf("unexpected pixel token %q", got)
	}
	if UnsubscribeToken(secret, user, "x") != DocumentUnsubscribeToken(secret, user, "x") {
		t.Fatal("expected document tokens to use the same scheme")
	}
	want := "https://outline.test/api/subscriptions.delete?documentId=doc&token=" +
		DocumentUnsubscribeToken(secret, user, "doc") + "&userId=" + user
	if got := DocumentUnsubscribeURL("https://outline.test", secret, user, "doc"); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	want = "https://outline.test/api/notifications.pixel?token=" + PixelToken(secret, "n1") + "&id=n1"
	if got := PixelURL("https://outline.test", secret, "n1"); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}
