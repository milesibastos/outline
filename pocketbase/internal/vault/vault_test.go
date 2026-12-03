package vault_test

import (
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/milesibastos/outline/pocketbase/internal/vault"
)

const key = "5a1e0c2f8b3d4e6f7a8b9c0d1e2f3a4b5c6d7e8f9a0b1c2d3e4f5a6b7c8d9e0f"

func TestRoundTrip(t *testing.T) {
	enc, err := vault.Encrypt(key, "Test secret")
	if err != nil {
		t.Fatal(err)
	}
	var got string
	if err := vault.Decrypt(key, enc, &got); err != nil || got != "Test secret" {
		t.Fatalf("got %q, %v", got, err)
	}
	other := strings.Repeat("ab", 32)
	if err := vault.Decrypt(other, enc, &got); err == nil {
		t.Fatal("decrypted with another key")
	}
	if _, err := vault.Encrypt("short", "x"); err != vault.ErrKey {
		t.Fatalf("err = %v", err)
	}
}

// TestEmptyValues reads the values Encrypted.ts's getter treats as the
// column's default as no value.
func TestEmptyValues(t *testing.T) {
	for _, v := range []any{nil, map[string]any{}, []string{}} {
		enc, err := vault.Encrypt(key, v)
		if err != nil {
			t.Fatal(err)
		}
		got := "unchanged"
		if err := vault.Decrypt(key, enc, &got); err != nil || got != "unchanged" {
			t.Fatalf("%v: got %q, %v", v, got, err)
		}
	}
}

// TestReadsNodeValues decrypts a value encrypted by Encrypted.ts's encrypt,
// when node is installed.
func TestReadsNodeValues(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is not installed")
	}
	script := `const c=require("crypto");const iv=c.randomBytes(16);` +
		`const x=c.createCipheriv("aes-256-cbc",Buffer.from(process.env.K,"hex"),iv);` +
		`process.stdout.write(Buffer.concat([iv,x.update(JSON.stringify("ol_whs_abc"),"utf-8"),x.final()]).toString("base64"))`
	cmd := exec.Command("node", "-e", script)
	cmd.Env = append(os.Environ(), "K="+key)
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	var got string
	if err := vault.Decrypt(key, string(out), &got); err != nil || got != "ol_whs_abc" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestTokens(t *testing.T) {
	enc := vault.EncryptToken(key, "access")
	if got, err := vault.DecryptToken(key, enc); enc == "access" || got != "access" || err != nil {
		t.Fatalf("encrypted %q, decrypted %q, %v", enc, got, err)
	}

	// Without a usable key, and for no token, the value is kept as it is.
	for _, c := range []struct{ key, token string }{{"", "access"}, {"short", "access"}, {key, ""}} {
		if got := vault.EncryptToken(c.key, c.token); got != c.token {
			t.Fatalf("EncryptToken(%q, %q) = %q", c.key, c.token, got)
		}
		if got, err := vault.DecryptToken(c.key, c.token); got != c.token || err != nil {
			t.Fatalf("DecryptToken(%q, %q) = %q, %v", c.key, c.token, got, err)
		}
	}

	// A value that is not encrypted text was written in plain text, but
	// encrypted text under another key is never read as a token.
	if got, err := vault.DecryptToken(key, "plain-token"); got != "plain-token" || err != nil {
		t.Fatalf("plain text read as %q, %v", got, err)
	}

	// 64 hex digits (a GitLab token) are valid base64 of 48 bytes, the
	// shape of encrypted text, but still plain text.
	hexToken := strings.Repeat("de6780bc", 8)
	if got, err := vault.DecryptToken(key, hexToken); got != hexToken || err != nil {
		t.Fatalf("hex token read as %q, %v", got, err)
	}
	if got, err := vault.DecryptToken(strings.Repeat("ab", 32), enc); got != "" || !errors.Is(err, vault.ErrBadDecrypt) {
		t.Fatalf("decrypted with another key: %q, %v", got, err)
	}
}
