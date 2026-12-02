package encrypted_test

import (
	"errors"
	"testing"

	"github.com/milesibastos/outline/pocketbase/internal/encrypted"
)

const key = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// nodeValue is "ol_sk_secret" as the Node server's Encrypted decorator stores
// it, encrypt(JSON.stringify(value)), with key and an IV of 16 bytes of 7,
// base64 encoded as import-postgres copies it.
const nodeValue = "BwcHBwcHBwcHBwcHBwcHB2mdxXFMUgd/PtnFhQ60JT4="

// rawValue is "ol_sk_secret" encrypted without the decorator's JSON
// encoding, which the decorator's getter cannot parse.
const rawValue = "BwcHBwcHBwcHBwcHBwcHB3nQK59+h9pHhEMTBTK9W7Y="

func TestDecryptsNodeValues(t *testing.T) {
	got, err := encrypted.Decrypt(key, nodeValue)
	if err != nil || got != "ol_sk_secret" {
		t.Fatalf("Decrypt = %q, %v", got, err)
	}
}

func TestRoundTrip(t *testing.T) {
	for _, value := range []string{"", "a", "exactly sixteen!", "ol_sk_" + key} {
		stored, err := encrypted.Encrypt(key, value)
		if err != nil {
			t.Fatal(err)
		}
		again, _ := encrypted.Encrypt(key, value)
		if stored == again {
			t.Fatal("expected a random IV per value")
		}
		if got, err := encrypted.Decrypt(key, stored); err != nil || got != value {
			t.Fatalf("round trip of %q = %q, %v", value, got, err)
		}
	}
}

func TestErrors(t *testing.T) {
	if _, err := encrypted.Encrypt("short", "x"); !errors.Is(err, encrypted.ErrKey) {
		t.Fatalf("expected ErrKey, got %v", err)
	}
	if _, err := encrypted.Decrypt(key, "bm90IGNpcGhlcnRleHQ="); !errors.Is(err, encrypted.ErrCiphertext) {
		t.Fatalf("expected ErrCiphertext, got %v", err)
	}
	other := "f" + key[1:]
	if got, err := encrypted.Decrypt(other, nodeValue); err == nil && got == "ol_sk_secret" {
		t.Fatal("decrypted with the wrong key")
	}
	if got, err := encrypted.Decrypt(key, ""); err != nil || got != "" {
		t.Fatalf("empty value = %q, %v", got, err)
	}
	if _, err := encrypted.Decrypt(key, rawValue); !errors.Is(err, encrypted.ErrCiphertext) {
		t.Fatalf("expected ErrCiphertext for a value without JSON encoding, got %v", err)
	}
}
