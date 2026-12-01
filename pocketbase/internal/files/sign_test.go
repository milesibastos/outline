package files

import (
	"net/url"
	"testing"
	"time"
)

// nodeToken has the exact layout jsonwebtoken (used by Outline's Node server)
// emits for JWT.sign({key, type: "attachment"}, "node-secret", {expiresIn}):
// HS256, claims {key, type, iat, exp}. It expires in 2100.
const nodeToken = "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJrZXkiOiJ1cGxvYWRzL3UvaS9hLnBuZyIsInR5cGUiOiJhdHRhY2htZW50IiwiaWF0IjoxNzY0NjEyMDAwLCJleHAiOjQxMDI0NDQ4MDB9._4RRZvCzWJS_lS5si2yFj0nWDtnAJaVJxDPRxeYbcF4"

func TestVerifyAcceptsNodeServerTokens(t *testing.T) {
	key, err := Config{SecretKey: "node-secret"}.VerifyDownload(nodeToken)
	if err != nil || key != "uploads/u/i/a.png" {
		t.Fatalf("key %q, err %v", key, err)
	}
	if _, err := (Config{SecretKey: "other"}).VerifyDownload(nodeToken); err == nil {
		t.Fatal("token accepted with the wrong secret")
	}
}

func TestSignatures(t *testing.T) {
	c := Config{SecretKey: "s", URL: "https://x.test"}

	up, err := c.SignUpload("uploads/u/i/a.png")
	if err != nil {
		t.Fatal(err)
	}
	if c.VerifyUpload(up, "uploads/u/i/a.png") != nil {
		t.Fatal("valid upload signature rejected")
	}
	if c.VerifyUpload(up, "uploads/u/i/b.png") == nil {
		t.Fatal("upload signature accepted for another key")
	}
	if _, err := c.VerifyDownload(up); err == nil {
		t.Fatal("upload signature accepted for download")
	}
	if (Config{SecretKey: "other"}).VerifyUpload(up, "uploads/u/i/a.png") == nil {
		t.Fatal("signature accepted with another secret")
	}

	expired, _ := sign("s", "k", tokenTypeDownload, time.Now().Add(-time.Hour), time.Minute)
	if _, err := c.VerifyDownload(expired); err == nil {
		t.Fatal("expired signature accepted")
	}

	if _, err := (Config{}).SignedURL("k", 0); err == nil {
		t.Fatal("signing without a secret should fail")
	}
}

func TestSignedURLIsStableWithinWindow(t *testing.T) {
	c := Config{SecretKey: "s", URL: "https://x.test"}
	a, _ := c.SignedURL("uploads/u/i/a.png", DefaultSignedURLExpires)
	b, _ := c.SignedURL("uploads/u/i/a.png", DefaultSignedURLExpires)
	if a != b {
		// The two calls straddled a window boundary; try once more.
		b, _ = c.SignedURL("uploads/u/i/a.png", DefaultSignedURLExpires)
		a, _ = c.SignedURL("uploads/u/i/a.png", DefaultSignedURLExpires)
		if a != b {
			t.Fatal("signed URLs should be stable within the signing window")
		}
	}
	u, _ := url.Parse(a)
	key, err := c.VerifyDownload(u.Query().Get("sig"))
	if err != nil || key != "uploads/u/i/a.png" {
		t.Fatalf("key %q, err %v", key, err)
	}

	if w := signingWindow(DefaultSignedURLExpires); w != 150*time.Second {
		t.Fatalf("window = %v", w)
	}
	if w := signingWindow(7 * 24 * time.Hour); w != maxSigningWindow {
		t.Fatalf("window = %v", w)
	}
	if SignedURLMinimumLifetime(DefaultSignedURLExpires) != 150*time.Second {
		t.Fatal("unexpected minimum lifetime")
	}
}
